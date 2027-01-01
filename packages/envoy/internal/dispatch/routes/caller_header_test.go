//go:build testhooks

package routes

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/callerheadertest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	callerAlice = "alice@d.example"
	callerBob   = "bob@d.example"
	callerCarol = "carol@d.example"
)

const (
	callerSharedToken = "caller-header-shared-token"
	callerSession     = "ses_caller_header"
	callerProject     = "CALL"
)

const (
	credentialCookie   = "a signed-in person's cookie"
	credentialPersonal = "a personal token"
	credentialShared   = "the shared token"
	credentialCut      = "a broker token with a cut"
	credentialSession  = "a session's broker token"
)

type callerCredential struct {
	name    string
	present func(t *testing.T, request *http.Request)
	me      map[string]any
	expiry  string
}

type callerRig struct {
	mux      *routing.RecordingMux
	sessions *peoplestore.PgSessionStore
	broker   *ciphertokentest.StubBroker
	holder   *ciphertokentest.Caller
	sent     int
}

func newCallerRig(t *testing.T) *callerRig {
	t.Helper()
	database := storetest.Open(t)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	broker := ciphertokentest.NewStubBroker(t)
	accountToken := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(accountToken, []byte("caller-header-account-token\n"), 0o600); err != nil {
		t.Fatalf("write Dispatch's account token at the broker: %v", err)
	}
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL:         broker.Server.URL,
		Account:           ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", accountToken),
		Origins:           []string{devSignInOrigin},
		Replay:            dpopreplay.NewDPoPProofs(database.Pool),
		Address:           auth.ForwardedAddress,
		ServesReadOnly:    true,
		ServesResults:     true,
		ServesApproveOnly: true,
	})
	if err != nil {
		t.Fatalf("build the broker token verifier: %v", err)
	}
	ctx, err := BuildAppContext(withDocuments(t, AppContextOptions{
		SigningKey:   testSigningKey,
		People:       people,
		Sessions:     sessions,
		Identity:     identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
		Store:        database,
		ServerURL:    devSignInOrigin,
		DevSignIn:    true,
		AgentTokens:  sharedAgentTokens(t, callerSharedToken),
		BrokerTokens: verifier,
		Lifetime:     t.Context(),
	}))
	if err != nil {
		t.Fatalf("build context: %v", err)
	}
	mux := &routing.RecordingMux{}
	_, background := mountOn(ctx, mux, api.Register, roles.All)
	cleanupRouterBackground(t, background)
	for _, login := range []string{callerAlice, callerBob, callerCarol} {
		if err := people.Record(t.Context(), login); err != nil {
			t.Fatalf("record %s as signed in: %v", login, err)
		}
	}
	return &callerRig{mux: mux, sessions: sessions, broker: broker, holder: ciphertokentest.NewCaller(t)}
}

func (rig *callerRig) request(method, path, body string) *http.Request {
	rig.sent++
	var reader io.Reader = http.NoBody
	if body != "" {
		reader = strings.NewReader(body)
	}
	request := httptest.NewRequest(method, devSignInOrigin+path, reader)
	request.RemoteAddr = "127.0.0.1:40000"
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("User-Agent", fmt.Sprintf("caller-header/%d", rig.sent))
	if method != http.MethodGet {
		request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("caller-header-%d", rig.sent))
	}
	return request
}

func (rig *callerRig) serve(request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	rig.mux.ServeHTTP(response, request)
	return response
}

func (rig *callerRig) send(t *testing.T, credential callerCredential, method, path, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	request := rig.request(method, path, body)
	credential.present(t, request)
	response := rig.serve(request)
	if response.Code != want {
		t.Fatalf("%s %s with %s answered %d %s, want %d", method, path, credential.name, response.Code, response.Body.String(), want)
	}
	return response
}

func (rig *callerRig) cookie(t *testing.T, name, login string, keys auth.SigningKeys) callerCredential {
	t.Helper()
	generation, err := rig.sessions.EnsureSession(t.Context(), login)
	if err != nil {
		t.Fatalf("ensure %s's session: %v", login, err)
	}
	cookie := signedInCookie(t, login, generation, keys)
	return callerCredential{name: name, present: func(_ *testing.T, request *http.Request) { request.AddCookie(cookie) }}
}

func bearer(name, token string) callerCredential {
	return callerCredential{name: name, present: func(_ *testing.T, request *http.Request) {
		request.Header.Set("Authorization", "Bearer "+token)
	}}
}

func (rig *callerRig) brokerToken(name, token string, answer ciphertoken.Introspection) callerCredential {
	rig.broker.Says(token, answer)
	return callerCredential{name: name, present: func(t *testing.T, request *http.Request) {
		t.Helper()
		signed := rig.holder.Signed(t, request.Method, devSignInOrigin+request.URL.Path, token)
		request.Header.Set("Authorization", signed.Header.Get("Authorization"))
		request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	}}
}

func (rig *callerRig) personalToken(t *testing.T, owner callerCredential, name string, scopes ...string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"name": name, "scopes": scopes})
	if err != nil {
		t.Fatalf("encode the token's request: %v", err)
	}
	var minted struct {
		Token string `json:"token"`
	}
	response := rig.send(t, owner, http.MethodPost, "/api/v1/me/agent-tokens", string(body), http.StatusCreated)
	if err := json.Unmarshal(response.Body.Bytes(), &minted); err != nil || minted.Token == "" {
		t.Fatalf("the minted token %s answers no plaintext (%v)", response.Body.String(), err)
	}
	return minted.Token
}

func (rig *callerRig) withMe(t *testing.T, credential callerCredential) callerCredential {
	t.Helper()
	response := rig.send(t, credential, http.MethodGet, "/api/v2/me", "", http.StatusOK)
	if err := json.Unmarshal(response.Body.Bytes(), &credential.me); err != nil || credential.me == nil {
		t.Fatalf("GET /api/v2/me with %s answered %s, which is no JSON object (%v)", credential.name, response.Body.String(), err)
	}
	credential.expiry = response.Header().Get("Dispatch-Token-Expires")
	return credential
}

type callerCredentials struct {
	resolved []callerCredential
	refused  []callerCredential
	signOut  callerCredential
}

func (rig *callerRig) credentials(t *testing.T) callerCredentials {
	t.Helper()
	cookie := rig.withMe(t, rig.cookie(t, credentialCookie, callerAlice, testSigningKey))
	personal := rig.withMe(t, bearer(credentialPersonal, rig.personalToken(t, cookie, "caller-header", "person", "approve")))
	shared := rig.withMe(t, bearer(credentialShared, callerSharedToken))
	expires := time.Now().Add(time.Hour)
	cutAnswer := ciphertokentest.NarrowedAnswers(t, rig.holder.JKT(), callerSession, expires.Unix())["machine-login-with-a-cut"]
	if cutAnswer.AsOf == "" {
		t.Fatal("the golden machine-login-with-a-cut answer names no cut")
	}
	cutAnswer.AsOf = time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	cutAnswer.Person = callerAlice
	cut := rig.withMe(t, rig.brokerToken(credentialCut, "caller-header-cut-token", cutAnswer))
	session := rig.withMe(t, rig.brokerToken(credentialSession, "caller-header-session-token", ciphertoken.Introspection{
		Active:       true,
		Session:      callerSession,
		Person:       callerAlice,
		ProjectScope: cipheroauth.ProjectScopeNamed,
		Projects:     []string{callerProject},
		Scope:        "dispatch.write",
		ExpiresAt:    expires.Unix(),
		ValidFor:     new(int64(8)),
		ClientID:     cipheroauth.ExchangeClientID,
		Thumbprint:   rig.holder.JKT(),
	}))
	resolved := []callerCredential{cookie, personal, shared, cut, session}
	for index, one := range resolved {
		for _, other := range resolved[index+1:] {
			if reflect.DeepEqual(one.me, other.me) {
				t.Fatalf("GET /api/v2/me answers %s and %s alike, %v: the walk could not tell their headers apart", one.name, other.name, one.me)
			}
		}
	}
	return callerCredentials{
		resolved: resolved,
		refused: []callerCredential{
			bearer("a personal token nobody minted", "dsp_callerheadernobodyminted0000000000"),
			rig.cookie(t, "a cookie signed under a key the server does not hold", callerAlice, auth.SingleSigningKey("another-signing-key")),
		},
		signOut: rig.withMe(t, rig.cookie(t, credentialCookie, callerCarol, testSigningKey)),
	}
}

type callerProbe struct {
	method, path, body string
}

type callerRow struct {
	noCaller string
	takes    []string
	probes   []callerProbe
	socket   bool
	signsOut bool
}

var tableRowTakes = map[string][]string{
	"any":     {credentialCookie, credentialPersonal, credentialShared, credentialCut, credentialSession},
	"bearer":  {credentialPersonal, credentialShared, credentialCut, credentialSession},
	"browser": {credentialCookie},
	"sign-in": {credentialCookie},
	"public":  nil,
}

func callerRowsBesideTheTable(room string) map[string]callerRow {
	get := func(path string) []callerProbe { return []callerProbe{{method: http.MethodGet, path: path}} }
	cookieOnly := []string{credentialCookie}
	return map[string]callerRow{
		"GET /auth/whoami":   {takes: []string{credentialCookie, credentialPersonal}, probes: get("/auth/whoami")},
		"POST /auth/logout":  {takes: cookieOnly, signsOut: true, probes: []callerProbe{{method: http.MethodPost, path: "/auth/logout"}}},
		githubapi.Prefix:     {takes: cookieOnly, probes: get(githubapi.Prefix + "repos/o/r/pulls/1")},
		"GET /ws/doc/{room}": {takes: []string{credentialCookie, credentialPersonal, credentialCut, credentialSession}, socket: true, probes: get("/ws/doc/" + room)},
		"GET /ws/live":       {takes: tableRowTakes["any"], socket: true, probes: get("/ws/live")},
		"GET /auth/start": {
			noCaller: "it sends a browser to the sign-in issuer before anyone has signed in, reading no credential",
			probes:   get("/auth/start?next=/"),
		},
		"GET /auth/callback": {
			noCaller: "it signs a person in from the issuer's answer, reading no credential the request presents",
			probes:   get("/auth/callback?code=c&state=s"),
		},
		"GET /auth/_dev/signin": {
			noCaller: "it issues the cookie of the person it names on the loopback dev server, reading no credential the request presents",
			probes:   get("/auth/_dev/signin?login=dave@d.example&next=/"),
		},
		"POST /auth/passkey/register/begin": {
			noCaller: "it starts a passkey enrollment from the link its body names, reading no credential the request presents",
			probes:   []callerProbe{{method: http.MethodPost, path: passkeyRegisterBeginPath.Pattern(), body: "{}"}},
		},
		"POST /auth/passkey/register/finish": {
			noCaller: "it enrolls a passkey by its ceremony's signed state and signs that person in, reading no credential the request presents",
			probes:   []callerProbe{{method: http.MethodPost, path: passkeyRegisterFinishPath.Pattern(), body: "{}"}},
		},
		"POST /auth/passkey/login/begin": {
			noCaller: "it starts a passkey sign-in before anyone has signed in, reading no credential the request presents",
			probes:   []callerProbe{{method: http.MethodPost, path: passkeyLoginBeginPath.Pattern(), body: "{}"}},
		},
		"POST /auth/passkey/login/finish": {
			noCaller: "it signs a person in by their passkey and its ceremony's signed state, reading no credential the request presents",
			probes:   []callerProbe{{method: http.MethodPost, path: passkeyLoginFinishPath.Pattern(), body: "{}"}},
		},
		"POST /auth/github/start":    {takes: cookieOnly, probes: []callerProbe{{method: http.MethodPost, path: githubLinkStartPath}}},
		"POST /auth/github/complete": {probes: []callerProbe{{method: http.MethodPost, path: githubLinkCompletePath}}},
		"GET /auth/github/callback": {
			noCaller: "it relays GitHub's answer by its signed state, reading no credential the request presents",
			probes:   get(githubLinkCallbackPath + "?code=c&state=s"),
		},
		"GET /auth/github/complete": {
			noCaller: "it answers the relay page, reading nothing of the request",
			probes:   get(githubLinkCompletePath),
		},
		"POST /api/csp-reports": {
			noCaller: "it takes a browser's policy reports from every caller, reading no credential",
			probes:   []callerProbe{{method: http.MethodPost, path: cspReportsRoute, body: "{}"}},
		},
		"POST /api/v2/rum/forward":       {takes: cookieOnly, probes: []callerProbe{{method: http.MethodPost, path: rumForwardPath, body: "{}"}}},
		"POST /api/internal/rum/forward": {takes: cookieOnly, probes: []callerProbe{{method: http.MethodPost, path: "/api/internal/rum/forward", body: "{}"}}},
		"/": {
			noCaller: "the dashboard's files, and the JSON refusal of a path no route answers, read no credential",
			probes:   []callerProbe{{method: http.MethodGet, path: "/"}, {method: http.MethodGet, path: "/api/v1/no-such-route"}},
		},
	}
}

var probeWildcard = regexp.MustCompile(`\{([a-z_]+)(?:\.\.\.)?\}`)

var stateProbeBodies = map[string]string{
	"PUT /api/v2/asks/{id}/state":                          `{"state":"resolved"}`,
	"PUT /api/v2/comments/{id}/state":                      `{"state":"open"}`,
	"PUT /api/v2/going-runs/{id}/state":                    `{"state":"stopped"}`,
	"PUT /api/v2/messages/{id}/deliveries/{attempt}/state": `{"state":"accepted"}`,
	"PUT /api/v2/results/{id}/state":                       `{"state":"retracted","reason":"a probe"}`,
}

func tableRow(pattern, auth string) (callerRow, bool) {
	takes, known := tableRowTakes[auth]
	method, path, _ := strings.Cut(pattern, " ")
	path = probeWildcard.ReplaceAllStringFunc(path, func(wildcard string) string {
		switch probeWildcard.FindStringSubmatch(wildcard)[1] {
		case "number", "attempt":
			return "1"
		case "id":
			return "00000000-0000-4000-8000-000000000000"
		}
		return "x"
	})
	body := ""
	if method != http.MethodGet {
		body = cmp.Or(stateProbeBodies[pattern], "{}")
	}
	return callerRow{takes: takes, probes: []callerProbe{{method: method, path: path, body: body}}}, known
}

func (rig *callerRig) routeTable(t *testing.T) map[string]string {
	t.Helper()
	type indexEntry struct {
		Method string `json:"method"`
		Path   string `json:"path"`
		Auth   string `json:"auth"`
	}
	var v1 struct {
		Routes []indexEntry `json:"routes"`
	}
	var v2 struct {
		Items []indexEntry `json:"items"`
	}
	table := map[string]string{}
	for path, index := range map[string]any{"/api/v1": &v1, "/api/v2": &v2} {
		response := rig.serve(rig.request(http.MethodGet, path, ""))
		if err := json.Unmarshal(response.Body.Bytes(), index); err != nil || response.Code != http.StatusOK {
			t.Fatalf("GET %s answered %d %s (%v), want the table's index", path, response.Code, response.Body.String(), err)
		}
	}
	for _, entry := range slices.Concat(v1.Routes, v2.Items) {
		table[entry.Method+" "+entry.Path] = entry.Auth
	}
	if len(v1.Routes) == 0 || len(v2.Items) == 0 {
		t.Fatalf("the indexes list %d routes of /api/v1 and %d of /api/v2, want both versions' tables", len(v1.Routes), len(v2.Items))
	}
	maps.Copy(table, internalRows(t, rig.mux))
	return table
}

func (rig *callerRig) document(t *testing.T, owner callerCredential) string {
	t.Helper()
	rig.send(t, owner, http.MethodPost, "/api/v1/projects", `{"key":"`+callerProject+`","name":"Caller header"}`, http.StatusCreated)
	response := rig.send(t, owner, http.MethodPost, "/api/v1/projects/"+callerProject+"/artifacts", `{"name":"caller.md","content":"# Caller\n"}`, http.StatusCreated)
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil || created.Artifact.ID == "" {
		t.Fatalf("the document's create answered %s, naming no id (%v)", response.Body.String(), err)
	}
	return created.Artifact.ID
}

type callerAnswer struct {
	status  int
	header  http.Header
	body    []byte
	counted bool
	agent   string
}

type callerWalk struct {
	rig         *callerRig
	logged      *logBuffer
	credentials callerCredentials
	server      *httptest.Server
	requests    int
	failures    []string
}

func (walk *callerWalk) fail(at, format string, args ...any) {
	walk.failures = append(walk.failures, at+": "+fmt.Sprintf(format, args...))
}

func (walk *callerWalk) row(t *testing.T, pattern string, row callerRow) {
	t.Helper()
	presented := slices.Clone(walk.credentials.resolved)
	if row.signsOut {
		presented[0] = walk.credentials.signOut
	}
	presented = append(presented, walk.credentials.refused...)
	for _, probe := range row.probes {
		for _, credential := range presented {
			walk.judge(t, pattern, row, probe, &credential)
		}
		walk.judge(t, pattern, row, probe, nil)
	}
}

// accessLineField is what an access line holds under name, in the text form and in the JSON form.
func accessLineField(line, name string) string {
	var members map[string]json.RawMessage
	if json.Unmarshal([]byte(line), &members) == nil {
		var text string
		if json.Unmarshal(members[name], &text) == nil {
			return text
		}
		return string(members[name])
	}
	_, after, found := strings.Cut(line, " "+name+"=")
	if !found {
		return ""
	}
	value, _, _ := strings.Cut(after, " ")
	return value
}

func (walk *callerWalk) judge(t *testing.T, pattern string, row callerRow, probe callerProbe, credential *callerCredential) {
	t.Helper()
	walk.requests++
	name := "no credential"
	if credential != nil {
		name = credential.name
	}
	at := fmt.Sprintf("%s: %s %s with %s", pattern, probe.method, probe.path, name)
	answer, failed := walk.send(t, row, probe, credential)
	if failed != "" {
		walk.fail(at, "%s", failed)
		return
	}
	at += fmt.Sprintf(", answered %d", answer.status)
	values := answer.header.Values(callerheadertest.Header)
	if row.noCaller != "" {
		if len(values) > 0 {
			walk.fail(at, "the row resolves no caller (%s), and the answer carries %s %q", row.noCaller, callerheadertest.Header, values)
		}
		return
	}
	line := testwait.Next(t, at+": its access-log line", walk.logged.Stream(), func(line string) bool {
		return len(accesslogtest.Lines(line)) == 1 && accessLineField(line, "user_agent") == answer.agent
	})
	kind := accessLineField(line, "caller_kind")
	switch {
	case credential == nil || credential.me == nil:
		if len(values) > 0 {
			walk.fail(at, "a request with %s carries %s %q", name, callerheadertest.Header, values)
		}
	case kind != accesslog.KindAnonymous:
		if problem := callerheadertest.Difference(values, credential.me); problem != "" {
			walk.fail(at, "its credential resolved (caller_kind=%s) and %s", kind, problem)
		}
	default:
		if len(values) > 0 {
			walk.fail(at, "its credential did not resolve (caller_kind=%s) and the answer carries %s %q", kind, callerheadertest.Header, values)
		}
		if slices.Contains(row.takes, name) {
			walk.fail(at, "the row takes %s and this request never resolved it (caller_kind=%s): send the row a request that reaches its caller's resolution", name, kind)
		}
	}
	if pattern == "GET /ws/doc/{room}" && credential != nil && credential.name == credentialPersonal {
		if answer.status != http.StatusSwitchingProtocols {
			walk.fail(at, "the personal token's document socket did not upgrade")
		}
		hostname, err := os.Hostname()
		if err != nil {
			t.Fatalf("read the document service's process name: %v", err)
		}
		if process := answer.header.Values(docs.ProcessHeader); len(process) != 1 || process[0] != hostname {
			walk.fail(at, "the upgrade's %s is %q, want one %q", docs.ProcessHeader, process, hostname)
		}
		if expiry := answer.header.Values("Dispatch-Token-Expires"); credential.expiry == "" || len(expiry) != 1 || expiry[0] != credential.expiry {
			walk.fail(at, "the upgrade's Dispatch-Token-Expires is %q, want one %q from the same token's /api/v2/me answer", expiry, credential.expiry)
		}
	}
	if written := accessLineField(line, "bytes"); answer.counted && written != strconv.Itoa(len(answer.body)) {
		walk.fail(at, "the answer's body is %d bytes and its access-log line counts %s written beneath it", len(answer.body), written)
	}
}

func (walk *callerWalk) send(t *testing.T, row callerRow, probe callerProbe, credential *callerCredential) (answer callerAnswer, failed string) {
	t.Helper()
	request := walk.rig.request(probe.method, probe.path, probe.body)
	if credential != nil {
		credential.present(t, request)
	}
	if !row.socket {
		response := walk.rig.serve(request)
		return callerAnswer{status: response.Code, header: response.Header(), body: response.Body.Bytes(), counted: true, agent: request.UserAgent()}, ""
	}
	if walk.server == nil {
		server := httptest.NewServer(walk.rig.mux)
		t.Cleanup(func() { testwait.Returns(t, "the socket rows' HTTP server to close", server.Close) })
		walk.server = server
	}
	header := http.Header{}
	for _, name := range []string{"Cookie", "Authorization", "DPoP", "User-Agent"} {
		if value := request.Header.Get(name); value != "" {
			header.Set(name, value)
		}
	}
	conn, response, err := gws.DefaultDialer.Dial("ws"+strings.TrimPrefix(walk.server.URL, "http")+probe.path, header)
	if conn != nil {
		_ = conn.Close()
	}
	if response == nil {
		return callerAnswer{}, fmt.Sprintf("the upgrade was answered nothing: %v", err)
	}
	_ = response.Body.Close()
	return callerAnswer{status: response.StatusCode, header: response.Header, agent: request.UserAgent()}, ""
}

// TestEveryAuthenticatedAnswerNamesItsCaller holds R2 of dispatch://INFRA-7293 over its class,
// every pattern the server mounts, read from the mounting itself (mount, through routing.RecordingMux): a
// pattern mounted later with no row here fails. Each row of the API's table is a row by its
// declared auth (tableRowTakes); the router's own routes, the two sockets and the dashboard's files
// are rows of callerRowsBesideTheTable. A row that resolves a caller is sent each probe with each
// of five credentials - alice's cookie, a personal token of hers, the shared token, a broker token
// of hers with a cut and a session's broker token of hers - with two refused credentials and with
// none, and each answer is held to the contract:
//
//   - an answer whose credential resolved, which its access-log line says by naming a caller, a
//     refusal after the resolution and a socket's upgrade among them, carries one Dispatch-Caller,
//     an RFC 9651 Dictionary whose members are GET /api/v2/me's identity and cut for the same
//     credential, every member but member_kind and admin, member by member (callerheadertest.Difference);
//   - an answer whose line names no caller, and every answer to a refused credential or to none,
//     carries no Dispatch-Caller;
//   - each credential a row takes resolves on its probe, so no row passes by answering before its
//     caller's resolution;
//   - no answer's body differs from what the chain beneath the header wrote: its length is the
//     bytes its access-log line counted. The header's writer is outermost, outside the line, as
//     the Link writer of /api/v1 is (LinkSuccessor), so a writer that added, dropped or changed a
//     body byte's count makes the two differ; a socket's upgrade has no body of the route's and is
//     not counted.
//
// A row that resolves no caller says why, and none of its answers carries the header.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureAccessLog), whose access-log lines say whether each request's credential resolved.
func TestEveryAuthenticatedAnswerNamesItsCaller(t *testing.T) {
	started := time.Now()
	rig := newCallerRig(t)
	logged := captureAccessLog(t)
	credentials := rig.credentials(t)
	table := rig.routeTable(t)
	beside := callerRowsBesideTheTable(rig.document(t, credentials.resolved[0]))
	walk := &callerWalk{rig: rig, logged: logged, credentials: credentials}

	mounted := map[string]bool{}
	tableRows := 0
	for _, recorded := range rig.mux.Mounts {
		pattern := recorded.Pattern
		mounted[pattern] = true
		auth, inTable := table[pattern]
		row, besideTable := beside[pattern]
		switch {
		case inTable && besideTable:
			walk.fail(pattern, "is a row of the API's table and a row beside it, want one row")
			continue
		case inTable:
			tableRows++
			var known bool
			if row, known = tableRow(pattern, auth); !known {
				walk.fail(pattern, "declares the auth %q, which no rule of this test reads", auth)
				continue
			}
		case !besideTable:
			walk.fail(pattern, "is mounted, and no row of this test names it: add its row, with the credentials it resolves or why it resolves none")
			continue
		}
		walk.row(t, pattern, row)
	}
	for _, pattern := range slices.Sorted(maps.Keys(beside)) {
		if !mounted[pattern] {
			walk.fail(pattern, "is a row of this test that the server does not mount")
		}
	}

	t.Logf("walked %d mounted patterns, %d of them rows of the API's table, with %d requests in %s",
		len(mounted), tableRows, walk.requests, time.Since(started).Round(time.Millisecond))
	if len(walk.failures) > 0 {
		t.Errorf("%d of the %d requests over %d mounted patterns broke the header's contract:\n%s",
			len(walk.failures), walk.requests, len(mounted), strings.Join(walk.failures, "\n"))
	}
}

func (rig *callerRig) readWithLine(t *testing.T, logged *logBuffer, credential callerCredential, path string) (*httptest.ResponseRecorder, int64) {
	t.Helper()
	request := rig.request(http.MethodGet, path, "")
	credential.present(t, request)
	response := rig.serve(request)
	line := testwait.Next(t, "the access-log line of GET "+path+" with "+credential.name, logged.Stream(), func(line string) bool {
		return len(accesslogtest.Lines(line)) == 1 && accessLineField(line, "user_agent") == request.UserAgent()
	})
	return response, accesslogtest.Timings(t, line)[1]
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through captureAccessLog), whose access-log lines count each read's statements.
func TestAKeptCommentListAnswerNamesEachRequestsOwnCaller(t *testing.T) {
	rig := newCallerRig(t)
	logged := captureAccessLog(t)
	alice := rig.cookie(t, "alice's cookie", callerAlice, testSigningKey)
	bob := rig.cookie(t, "bob's cookie", callerBob, testSigningKey)
	rig.send(t, alice, http.MethodPost, "/api/v1/projects", `{"key":"`+callerProject+`","name":"Caller header"}`, http.StatusCreated)
	created := rig.send(t, alice, http.MethodPost, "/api/v1/issues", `{"project":"`+callerProject+`","title":"A list kept for its readers"}`, http.StatusCreated)
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &issue); err != nil || issue.Key == "" {
		t.Fatalf("the issue's create answered %s, naming no key (%v)", created.Body.String(), err)
	}
	for _, comment := range []string{"The first comment.", "The second comment."} {
		rig.send(t, alice, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", `{"body":"`+comment+`"}`, http.StatusCreated)
	}
	readers := []callerCredential{
		rig.withMe(t, bearer("alice's personal token", rig.personalToken(t, alice, "kept-list", "person"))),
		rig.withMe(t, bearer("bob's personal token", rig.personalToken(t, bob, "kept-list", "person"))),
		rig.withMe(t, bearer("alice's approving token", rig.personalToken(t, alice, "kept-list-approve", "person", "approve"))),
	}
	for index, one := range readers {
		for _, other := range readers[index+1:] {
			if reflect.DeepEqual(one.me, other.me) {
				t.Fatalf("GET /api/v2/me answers %s and %s alike, %v", one.name, other.name, one.me)
			}
		}
	}

	path := "/api/v1/issues/" + issue.Key + "/comments"
	var first *httptest.ResponseRecorder
	var built [2]int64
	for _, index := range []int{0, 1, 2, 0, 1, 2} {
		reader := readers[index]
		response, statements := rig.readWithLine(t, logged, reader, path)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s with %s answered %d %s, want 200", path, reader.name, response.Code, response.Body.String())
		}
		if first == nil {
			first = response
		}
		if !bytes.Equal(first.Body.Bytes(), response.Body.Bytes()) || response.Header().Get("ETag") == "" {
			t.Fatalf("GET %s with %s answered %s under %q, want the unchanged list and a validator",
				path, reader.name, response.Body.String(), response.Header().Get("ETag"))
		}
		owner := index % 2
		if built[owner] == 0 {
			built[owner] = statements
		} else if statements >= built[owner] {
			t.Fatalf("GET %s with %s sent %d statements after the reader's first read sent %d: the repeat was not answered from the kept answer",
				path, reader.name, statements, built[owner])
		}
		if problem := callerheadertest.Difference(response.Header().Values(callerheadertest.Header), reader.me); problem != "" {
			t.Errorf("the read of the comment list with %s (sending %d statements): %s", reader.name, statements, problem)
		}
	}
}

// A write sent twice under one Idempotency-Key, the second time with another credential of the
// same person, is answered the second time from what the key kept (request_keys.go):
// Idempotency-Replayed: ?1 and the first answer's body. The key keeps no caller, so the replay
// names the credential that sent it, whose GET /api/v2/me answer differs from the first's by its
// scopes.
func TestAKeyedReplayNamesTheReplayingCredential(t *testing.T) {
	t.Parallel()
	rig := newCallerRig(t)
	alice := rig.cookie(t, "alice's cookie", callerAlice, testSigningKey)
	made := rig.withMe(t, bearer("alice's token holding person", rig.personalToken(t, alice, "first", "person")))
	replaying := rig.withMe(t, bearer("alice's token holding person and approve", rig.personalToken(t, alice, "second", "person", "approve")))
	if reflect.DeepEqual(made.me, replaying.me) {
		t.Fatalf("GET /api/v2/me answers alice's two tokens alike, %v: the replay's header could not tell them apart", made.me)
	}
	const key = "caller-header-replay"
	send := func(credential callerCredential) *httptest.ResponseRecorder {
		request := rig.request(http.MethodPost, "/api/v1/projects", `{"key":"RPLY","name":"Replayed","actor":{"kind":"session","id":"ses_replay"}}`)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		credential.present(t, request)
		return rig.serve(request)
	}

	first := send(made)
	if first.Code != http.StatusCreated || first.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Fatalf("the write answered %d %s (%s: %q), want 201 and no replay", first.Code, first.Body.String(),
			contracts.IdempotencyReplayedHeader, first.Header().Get(contracts.IdempotencyReplayedHeader))
	}
	replay := send(replaying)
	if replay.Code != first.Code || replay.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" || !bytes.Equal(replay.Body.Bytes(), first.Body.Bytes()) {
		t.Fatalf("the write sent again under its key answered %d %s (%s: %q), want the first answer's %d %s replayed (?1)",
			replay.Code, replay.Body.String(), contracts.IdempotencyReplayedHeader, replay.Header().Get(contracts.IdempotencyReplayedHeader), first.Code, first.Body.String())
	}
	if problem := callerheadertest.Difference(first.Header().Values(callerheadertest.Header), made.me); problem != "" {
		t.Errorf("the first answer, to %s: %s", made.name, problem)
	}
	if problem := callerheadertest.Difference(replay.Header().Values(callerheadertest.Header), replaying.me); problem != "" {
		t.Errorf("the replay, to %s: %s", replaying.name, problem)
	}
}

func TestTheHeaderSaysThatACallerHasToSignIn(t *testing.T) {
	t.Parallel()
	rig := newCallerRig(t)
	const machine = "caller-header-machine"
	service := rig.withMe(t, rig.brokerToken("a service's broker token, with no person", "caller-header-service-token", ciphertoken.Introspection{
		Active:       true,
		Session:      callerSession,
		Service:      machine,
		ProjectScope: cipheroauth.ProjectScopePerson,
		Scope:        "dispatch.write",
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		ValidFor:     new(int64(8)),
		ClientID:     cipheroauth.ExchangeClientID,
		Thumbprint:   rig.holder.JKT(),
	}))
	want := []string{`kind="agent", session="` + callerSession + `", service="` + machine + `", project_scope="person", scopes=(), sign_in_required`}
	for _, request := range []struct {
		method, path, body string
		status             int
	}{
		{method: http.MethodGet, path: "/api/v1/issues", status: http.StatusOK},
		{method: http.MethodGet, path: "/api/v2/me", status: http.StatusOK},
		{method: http.MethodPost, path: "/api/v2/issues", body: `{"project":"` + callerProject + `","title":"x"}`, status: http.StatusForbidden},
	} {
		got := rig.send(t, service, request.method, request.path, request.body, request.status).Header().Values(callerheadertest.Header)
		if !slices.Equal(got, want) {
			t.Errorf("%s %s names the caller %q, want %q", request.method, request.path, got, want)
		}
		if difference := callerheadertest.Difference(got, service.me); difference != "" {
			t.Errorf("%s %s and GET /api/v2/me name the caller differently: %s", request.method, request.path, difference)
		}
	}
}
