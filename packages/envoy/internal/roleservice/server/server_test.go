package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/testnatscallout"
)

func startServer(t *testing.T, natsURL string) (base string, stop func() error) {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte("a token\n"), 0o600))
	return startServerAs(t, natsURL, token)
}

func startServerAs(t *testing.T, natsURL, token string, more ...string) (base string, stop func() error) {
	t.Helper()
	host, ports, err := testport.LoopbackPorts(1)
	require.NoError(t, err)
	address := net.JoinHostPort(host, strconv.Itoa(ports[0]))
	values, err := ReadSettings(append([]string{"NATS_URLS=" + natsURL, "NATS_SERVICE_TOKEN_FILE=" + token, "ENVOY_ROLE_LISTEN_ADDR=" + address}, more...))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	logs := &logtest.Buffer{}
	go func() { ended <- Run(ctx, values, slog.New(slog.NewJSONHandler(logs, nil))) }()
	stopped := false
	stop = func() error {
		stopped = true
		cancel()
		return testwait.Receive(t, "the service to stop", ended)
	}
	t.Cleanup(func() {
		if !stopped {
			require.NoError(t, stop(), logs.String())
		}
	})
	return "http://" + address, stop
}

func health(t testing.TB, base, path string) (int, listenerwire.Health) {
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, base+path, nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, listenerwire.Health{Error: err.Error()}
	}
	defer response.Body.Close()
	var body listenerwire.Health
	require.NoError(t, json.NewDecoder(response.Body).Decode(&body))
	return response.StatusCode, body
}

func awaitReady(t testing.TB, base string, status int) {
	t.Helper()
	testwait.Until(t, "/readyz to answer "+strconv.Itoa(status), func() (int, bool) {
		code, _ := health(t, base, "/readyz")
		return code, code == status
	})
	gauge := "0"
	if status == http.StatusOK {
		gauge = "1"
	}
	require.Contains(t, scrape(t, base), "\n"+ReadyMetric+" "+gauge+"\n", "the gauge says what /readyz says")
}

func TestTheServiceIsReadyWhileItIsConnectedAndServesAgainAfterALoss(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	proxy.Cut()
	base, _ := startServer(t, proxy.URL())
	awaitReady(t, base, http.StatusServiceUnavailable)
	code, body := health(t, base, "/healthz")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, listenerwire.HealthDegraded, body.Status)
	require.Equal(t, "no NATS connection", body.Error)
	proxy.Restore()
	awaitReady(t, base, http.StatusOK)
	session := newSession(t, url, sender, named("INFRA"))
	alone := session.send(t, sendOf(t, "publish.no-listener", named("INFRA"), nil))
	require.Equal(t, native.RoleSendOutcomeUnavailable, alone.Outcome, "a service with no listener is ready and says so")
	newStandIn(t, url, accepted())
	require.Equal(t, native.RoleSendOutcomeDelivered, session.send(t, sendOf(t, "publish.before", named("INFRA"), nil)).Outcome)
	proxy.Cut()
	awaitReady(t, base, http.StatusServiceUnavailable)
	proxy.Restore()
	awaitReady(t, base, http.StatusOK)
	testwait.Until(t, "a send after the loss to be delivered", func() (string, bool) {
		answer, err := session.ask(t, encoded(t, sendOf(t, "publish.after", named("INFRA"), nil)))
		if err != nil {
			return err.Error(), false
		}
		return answer.Outcome, answer.Outcome == native.RoleSendOutcomeDelivered
	})
}

func startCallout(t *testing.T, entries map[string]string) *testnatscallout.Hub {
	t.Helper()
	const account = "system:serviceaccount:example-ns:"
	var services []string
	for token, entry := range entries {
		services = append(services, entry+"="+account+token)
	}
	issued := time.Now()
	return testnatscallout.Start(t, strings.Join(services, " "), func(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
		if _, known := entries[raw]; !known {
			return "", false, time.Time{}, time.Time{}, errors.New("unknown token")
		}
		return account + raw, false, issued, issued.Add(time.Hour), nil
	})
}

// connectTo dials as a service of the hub's list. testnats.Connect first waits for a JetStream
// answer, which the grants of these services refuse.
func connectTo(t *testing.T, hub *testnatscallout.Hub, token string, options ...nats.Option) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(hub.URL(), append(options, nats.UserInfo(natscred.ServiceUser, token))...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

func TestADaemonSendsOnlyWhereBothSettingsNameIt(t *testing.T) {
	t.Parallel()
	hub := startCallout(t, map[string]string{
		"service": "role-service/-/*", "listener": "listener/example-hub/*",
		"both": "daemon/legion-infra/*", "entry-alone": "daemon/legion-core/*", "row-alone": "daemon/-/*",
	})
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte("service"), 0o600))
	const scope = `{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0}`
	base, _ := startServerAs(t, hub.URL(), token, `ENVOY_ROLE_TRUSTED_SCOPES=[{"kind":"daemon","identity":"legion-infra","scope":`+scope+`},{"kind":"daemon","identity":"legion-docs","scope":`+scope+`}]`)
	awaitReady(t, base, http.StatusOK)
	listener := standInOn(t, connectTo(t, hub, "listener"), accepted())
	refusals := make(chan error, 1)
	daemon := func(token, identity string) *caller {
		return callerOn(t, native.RoleCallerDaemon, identity, "", func(inbox nats.Option) *nats.Conn {
			return connectTo(t, hub, token, inbox, nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { refusals <- err }))
		})
	}
	send := sendOf(t, "legion-outbox:1", named("INFRA"), map[string]any{"source_session": nil})

	require.Equal(t, native.RoleSendOutcomeDelivered, daemon("both", "legion-infra").send(t, send).Outcome)
	require.Equal(t, answered{code: "403", text: "native: the authority of daemon legion-core does not match its verified context or configured scope"},
		daemon("entry-alone", "legion-core").send(t, send))
	unlisted := daemon("row-alone", "legion-docs")
	require.NoError(t, unlisted.conn.Publish(unlisted.subject, encoded(t, send)))
	refusal := testwait.Receive(t, "the hub's refusal", refusals)
	require.ErrorIs(t, refusal, nats.ErrPermissionViolation)
	require.ErrorContains(t, refusal, unlisted.subject)
	require.EqualValues(t, 1, listener.count.Load())
}

func TestTheServiceServesThroughTheAuthCalloutOnceItsTokenIsThere(t *testing.T) {
	t.Parallel()
	hub := startCallout(t, map[string]string{"service": "role-service/-/*", "listener": "listener/example-hub/*"})
	token := filepath.Join(t.TempDir(), "token")
	base, _ := startServerAs(t, hub.URL(), token)
	awaitReady(t, base, http.StatusServiceUnavailable)
	require.NoError(t, os.WriteFile(token, []byte("service"), 0o600))
	awaitReady(t, base, http.StatusOK)

	standInOn(t, connectTo(t, hub, "listener"), accepted())
	scope := named("INFRA")
	contextID := sessionContext(t, sender, scope)
	subject, err := native.RoleSendSubject(native.RoleCallerSession, sender, contextID)
	require.NoError(t, err)
	prefix, err := native.RoleServiceReplyPrefix(native.RoleCallerSession, sender, contextID)
	require.NoError(t, err)
	admin := hub.Admin(t)
	answers, err := admin.SubscribeSync(prefix + ".a")
	require.NoError(t, err)
	require.NoError(t, admin.PublishRequest(subject, prefix+".a", encoded(t, sendOf(t, "publish.callout", scope, nil))))
	message, err := answers.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	answer, err := native.DecodeRoleSendAnswer(message.Data)
	require.NoError(t, err, "%v", message.Header)
	require.Equal(t, native.RoleSendOutcomeDelivered, answer.Outcome, "%+v\n%s", answer, hub.ServerLog())
}

func TestTheServiceStopsWithNoNATSServer(t *testing.T) {
	t.Parallel()
	base, stop := startServer(t, "nats://"+testport.Refused(t))
	awaitReady(t, base, http.StatusServiceUnavailable)
	require.NoError(t, stop())
}

func TestTheServiceAnswersASendThatRunsWhenItIsStopped(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	address, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	base := "http://" + address.Addr().String()
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- runOn(ctx, conn, address, nil, slog.New(slog.DiscardHandler)) }()
	awaitReady(t, base, http.StatusOK)
	held, answer := make(chan struct{}), accepted()
	release := sync.OnceFunc(func() { close(held) })
	defer release()
	listener := newStandIn(t, url, func(request native.RolePassRequest) *native.RolePassAnswer {
		<-held
		return answer(request)
	})
	session := newSession(t, url, sender, named("INFRA"))
	running := session.begin(t, sendOf(t, "publish.running", named("INFRA"), nil))
	testwait.Receive(t, "the hand-over", listener.passes)
	stop()
	awaitReady(t, base, http.StatusServiceUnavailable)
	forged := encoded(t, sendOf(t, "publish.new", everyProject(), nil))
	testwait.Until(t, "a new send to find this process gone", func() (error, bool) {
		_, err := session.ask(t, forged)
		return err, errors.Is(err, nats.ErrNoResponders)
	})
	require.Equal(t, nats.CONNECTED, conn.Status(), "the connection stays open while a send runs")
	require.Empty(t, ended)
	release()
	require.Equal(t, native.RoleSendOutcomeDelivered, testwait.Receive(t, "the running send's answer", running).Outcome)
	require.NoError(t, testwait.Receive(t, "the service to stop", ended))
	require.Equal(t, nats.CLOSED, conn.Status())
}

func TestSettings(t *testing.T) {
	t.Parallel()
	const scope = `{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0}`
	urls, token := "NATS_URLS=nats://a:4222, nats://b:4222", "NATS_SERVICE_TOKEN_FILE=/run/token"
	trusted := func(rows string) []string { return []string{urls, token, "ENVOY_ROLE_TRUSTED_SCOPES=" + rows} }
	values, err := ReadSettings(append(trusted(`[{"kind":"daemon","identity":"daemon-a","scope":`+scope+`}]`), "ENVOY_ALLOW_REMOTE_NATS=1", "PATH=/bin"))
	require.NoError(t, err)
	require.Equal(t, []string{"nats://a:4222", "nats://b:4222"}, values.NATSURLs)
	require.Equal(t, ":9040", values.Listen)
	require.Equal(t, named("INFRA"), *values.Trusted.scopeOf(native.RoleServiceCaller{Kind: native.RoleCallerDaemon, Identity: "daemon-a"}))
	require.Nil(t, values.Trusted.scopeOf(native.RoleServiceCaller{Kind: native.RoleCallerDispatch, Identity: "daemon-a"}))
	remote, set := values.lookup("ENVOY_ALLOW_REMOTE_NATS")
	require.True(t, set)
	require.Equal(t, "1", remote)
	_, set = values.lookup("NATS_NKEY_SEED")
	require.False(t, set)
	_, err = ReadSettings([]string{urls, "NATS_SERVICE_GOOGLE_AUDIENCE=envoy-nats", "ENVOY_ROLE_LISTEN_ADDR=127.0.0.1:1"})
	require.NoError(t, err)
	row := func(kind, identity, scope string) string {
		return `{"kind":"` + kind + `","identity":"` + identity + `","scope":` + scope + `}`
	}
	const otherLayout = `{ "approve_only": false, "binding_generation": 0, "owner": "", "projects": ["INFRA"], "read_only": false, "scope": "named" }`
	values, err = ReadSettings(trusted("[ " + row("dispatch", "dispatch-a", otherLayout) + " ]"))
	require.NoError(t, err)
	require.Equal(t, named("INFRA"), *values.Trusted.scopeOf(native.RoleServiceCaller{Kind: native.RoleCallerDispatch, Identity: "dispatch-a"}))
	for _, refused := range []struct {
		name, names string
		environ     []string
	}{
		{"no servers", "NATS_URLS", []string{token}},
		{"blank servers", "NATS_URLS", []string{"NATS_URLS= , ", token}},
		{"credential in a server", "NATS_URLS", []string{"NATS_URLS=nats://user:secret@a:4222", token}},
		{"no credential", "NATS_SERVICE_TOKEN_FILE", []string{urls}},
		{"two credentials", "NATS_SERVICE_GOOGLE_AUDIENCE", []string{urls, token, "NATS_SERVICE_GOOGLE_AUDIENCE=envoy-nats"}},
		{"address with no port", "ENVOY_ROLE_LISTEN_ADDR", []string{urls, token, "ENVOY_ROLE_LISTEN_ADDR=localhost"}},
		{"port 0", "ENVOY_ROLE_LISTEN_ADDR", []string{urls, token, "ENVOY_ROLE_LISTEN_ADDR=:0"}},
		{"scopes that are no array", "ENVOY_ROLE_TRUSTED_SCOPES", trusted(`{}`)},
		{"null scopes", "ENVOY_ROLE_TRUSTED_SCOPES", trusted(`null`)},
		{"two arrays", "ENVOY_ROLE_TRUSTED_SCOPES", trusted(`[] []`)},
		{"unknown field", "ENVOY_ROLE_TRUSTED_SCOPES", trusted(`[{"kind":"daemon","identity":"a","scope":` + scope + `,"admin":true}]`)},
		{"no scope", "ENVOY_ROLE_TRUSTED_SCOPES", trusted(`[{"kind":"daemon","identity":"a"}]`)},
		{"scope that does not say read_only", "wants scope, read_only", trusted(`[` + row("daemon", "a", strings.Replace(scope, `"read_only":false,`, "", 1)) + `]`)},
		{"unknown member of a scope", "ENVOY_ROLE_TRUSTED_SCOPES", trusted(`[` + row("daemon", "a", strings.Replace(scope, `{`, `{"admin":true,`, 1)) + `]`)},
		{"unknown scope word", "ENVOY_ROLE_TRUSTED_SCOPES", trusted(`[` + row("daemon", "a", strings.Replace(scope, "named", "root", 1)) + `]`)},
		{"session row", "ENVOY_ROLE_TRUSTED_SCOPES", trusted(`[` + row("session", "ses_a", scope) + `]`)},
		{"listener row", "ENVOY_ROLE_TRUSTED_SCOPES", trusted(`[` + row("listener", "a", scope) + `]`)},
		{"identity of two tokens", "ENVOY_ROLE_TRUSTED_SCOPES", trusted(`[` + row("daemon", "a.b", scope) + `]`)},
		{"one identity twice", "ENVOY_ROLE_TRUSTED_SCOPES", trusted(`[` + row("daemon", "a", scope) + `,` + row("daemon", "a", scope) + `]`)},
	} {
		_, err := ReadSettings(refused.environ)
		require.ErrorContains(t, err, refused.names, refused.name)
		require.NotContains(t, err.Error(), "secret", refused.name)
	}
}
