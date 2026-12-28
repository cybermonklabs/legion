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
	"slices"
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
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"
)

func startServer(t *testing.T, natsURL string) (base string, stop func() error) {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte("a token\n"), 0o600))
	return startServerAs(t, natsURL, token)
}

func startServerAs(t *testing.T, natsURL, token string) (base string, stop func() error) {
	t.Helper()
	host, ports, err := testport.LoopbackPorts(1)
	require.NoError(t, err)
	address := net.JoinHostPort(host, strconv.Itoa(ports[0]))
	values, err := ReadSettings([]string{"NATS_URLS=" + natsURL, "NATS_SERVICE_TOKEN_FILE=" + token, "ENVOY_ROLE_LISTEN_ADDR=" + address})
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
	proxy := testnats.StartProxy(t, url, testnats.ProxyLatency(400*time.Millisecond))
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
	require.Equal(t, native.RoleSendOutcomeDelivered, session.send(t, sendOf(t, "publish.after", named("INFRA"), nil)).Outcome)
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

func connectTo(t *testing.T, hub *testnatscallout.Hub, token string) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(hub.URL(), nats.UserInfo(natscred.ServiceUser, token))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

func TestASendThatRunsWhileTheServiceConnectsAgainIsAnswered(t *testing.T) {
	t.Parallel()
	type running struct {
		conn    *nats.Conn
		proxy   *testnats.Proxy
		release func()
		passed  *nats.Subscription
	}
	status := func(t *testing.T, conn *nats.Conn, want nats.Status) {
		t.Helper()
		testwait.Eventually(t, "the service's connection to be "+want.String(), func() bool { return conn.Status() == want })
	}
	for _, row := range []struct {
		name            string
		wait            time.Duration
		meanwhile       func(t *testing.T, r running)
		outcome, reason string
	}{
		{"the service renews its login", 24 * time.Hour, func(t *testing.T, r running) {
			require.NoError(t, r.conn.ForceReconnect())
		}, native.RoleSendOutcomeUnavailable, native.RoleUnavailableMaybeStored},
		{"NATS ends the login and the listener answers after it", 24 * time.Hour, func(t *testing.T, r running) {
			r.proxy.Cut()
			status(t, r.conn, nats.RECONNECTING)
			r.proxy.Restore()
			status(t, r.conn, nats.CONNECTED)
			require.NoError(t, r.conn.FlushWithContext(testwait.Context(t)), "NATS has the service's subscriptions again")
			r.release()
		}, native.RoleSendOutcomeDelivered, ""},
		{"NATS ends the login and the listener answers meanwhile", time.Second, func(t *testing.T, r running) {
			r.proxy.Cut()
			status(t, r.conn, nats.RECONNECTING)
			r.release()
			_, err := r.passed.NextMsgWithContext(testwait.Context(t))
			require.NoError(t, err, "the listener's answer")
			r.proxy.Restore()
		}, native.RoleSendOutcomeUnavailable, native.RoleUnavailableMaybeStored},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.Start(t)
			proxy := testnats.StartProxy(t, url)
			token := filepath.Join(t.TempDir(), "token")
			require.NoError(t, os.WriteFile(token, []byte("a token"), 0o600))
			values, err := ReadSettings([]string{"NATS_URLS=" + proxy.URL(), "NATS_SERVICE_TOKEN_FILE=" + token})
			require.NoError(t, err)
			conn, err := dial(values, slog.New(slog.DiscardHandler))
			require.NoError(t, err)
			t.Cleanup(conn.Close)
			status(t, conn, nats.CONNECTED)
			newRigOn(t, conn, row.wait)
			held, answer := make(chan struct{}), accepted()
			release := sync.OnceFunc(func() { close(held) })
			t.Cleanup(release)
			listener := newStandIn(t, url, func(request native.RolePassRequest) *native.RolePassAnswer {
				<-held
				return answer(request)
			})
			observer := testnats.Connect(t, url)
			passed, err := observer.SubscribeSync(natsgrant.RoleServiceInbox + ".>")
			require.NoError(t, err)
			require.NoError(t, observer.Flush())
			sent := newSession(t, url, sender, named("INFRA")).begin(t, sendOf(t, "publish.running", named("INFRA"), nil))
			testwait.Receive(t, "the hand-over", listener.passes)
			row.meanwhile(t, running{conn, proxy, release, passed})
			got := testwait.Receive(t, "the running send's answer", sent)
			require.Equal(t, []string{row.outcome, row.reason, ""}, []string{got.Outcome, got.Reason, got.text})
		})
	}
}

func TestADaemonSendsOnlyWhereTheTrustedScopesNameIt(t *testing.T) {
	t.Parallel()
	seeds, users := map[string]string{}, []testnats.StaticUser(nil)
	admit := func(name string, publish, subscribe []string) {
		seed, public := testnats.User(t)
		seeds[name], users = seed, append(users, testnats.StaticUser{NKey: public, Publish: publish, Subscribe: subscribe})
	}
	service, passed := natsgrant.RoleService(), natsgrant.RolePassListener()
	admit("the service", service.Publish, service.Subscribe)
	admit("the listener", passed.Publish, passed.Subscribe)
	for _, project := range []string{"infra", "docs"} {
		subject, err := native.RoleSendSubject(native.RoleCallerDaemon, project, "")
		require.NoError(t, err)
		replies, err := native.RoleServiceReplyPrefix(native.RoleCallerDaemon, project, "")
		require.NoError(t, err)
		admit(project, []string{subject}, []string{replies + ".>"})
	}
	_, url := testnats.StartConfig(t, testnats.GrantedUsersConfig(users...), []string{"-js"}, false)
	connect := func(name string, options ...nats.Option) *nats.Conn {
		conn, err := nats.Connect(url, append(options, testnats.SeedOption(t, seeds[name]))...)
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		return conn
	}
	newRigOn(t, connect("the service", nats.CustomInboxPrefix(natsgrant.RoleServiceInbox)), native.RolePassWait)
	listener := standInOn(t, connect("the listener"), accepted())
	send := func(project string) answered {
		daemon := callerOn(t, native.RoleCallerDaemon, project, "", func(inbox nats.Option) *nats.Conn { return connect(project, inbox) })
		return daemon.send(t, sendOf(t, "legion-outbox:1", behind("daemon:"+project, named("INFRA")), map[string]any{"source_session": nil}))
	}
	require.Equal(t, native.RoleSendOutcomeDelivered, send("infra").Outcome)
	require.Equal(t, answered{RoleSendAnswer: native.RoleSendAnswer{
		PublicationID: "legion-outbox:1", Outcome: native.RoleSendOutcomeRefused, Reason: native.RoleSendRefusalForbiddenCaller,
	}}, send("docs"))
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

func TestAServiceWithNoTrustedScopesTakesDispatchsSends(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	base, _ := startServer(t, url)
	awaitReady(t, base, http.StatusOK)
	newStandIn(t, url, accepted())
	dispatch := newCaller(t, url, native.RoleCallerDispatch, "dispatch-a", "")
	fields := map[string]any{"source": "dispatch", "source_session": nil}
	require.Equal(t, native.RoleSendOutcomeDelivered, dispatch.send(t, sendOf(t, "publish.dispatch", behind("dispatch:dispatch-a", everyProject()), fields)).Outcome)
	require.Equal(t, native.RoleSendRefusalForbiddenCaller, dispatch.send(t, sendOf(t, "publish.narrow", behind("dispatch:dispatch-a", named("INFRA")), fields)).Reason)
}

func TestAWriteThatNATSDoesNotTakeEndsWhileItsAnswerCanStillGoOut(t *testing.T) {
	t.Parallel()
	values, err := ReadSettings([]string{"NATS_URLS=nats://" + testport.Refused(t), "NATS_SERVICE_TOKEN_FILE=" + filepath.Join(t.TempDir(), "token")})
	require.NoError(t, err)
	conn, err := dial(values, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	require.LessOrEqual(t, conn.Opts.FlusherTimeout, answerBound/2, "half of an answer's time is left to connect again and send it")
}

func runHere(t *testing.T, conn *nats.Conn) (base string, stop context.CancelFunc, ended <-chan error) {
	t.Helper()
	address, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runOn(ctx, conn, address, nil, slog.New(slog.DiscardHandler)) }()
	return "http://" + address.Addr().String(), stop, done
}

func TestTheServiceIsNotReadyWhereNATSRefusesItsSubscription(t *testing.T) {
	t.Parallel()
	granted := natsgrant.RoleService()
	for _, row := range []struct {
		name      string
		subscribe []string
	}{
		{"of sends", slices.DeleteFunc(slices.Clone(granted.Subscribe), func(subject string) bool { return strings.HasPrefix(subject, native.RoleServicePrefix) })},
		{"of all but its inbox", []string{natsgrant.RoleServiceInbox + ".>"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			config := func(subscribe []string) string {
				return testnats.GrantedUsersConfig(testnats.StaticUser{NKey: public, Publish: granted.Publish, Subscribe: subscribe})
			}
			hub, url := testnats.StartConfig(t, config(row.subscribe), []string{"-js"}, false)
			conn, err := nats.Connect(url, testnats.SeedOption(t, seed), nats.CustomInboxPrefix(natsgrant.RoleServiceInbox), nats.ReconnectWait(time.Millisecond), nats.MaxReconnects(-1))
			require.NoError(t, err)
			t.Cleanup(conn.Close)
			reconnect := func() {
				before := conn.Stats().Reconnects
				require.NoError(t, conn.ForceReconnect())
				testwait.Eventually(t, "a new connection", func() bool { return conn.IsConnected() && conn.Stats().Reconnects > before })
			}
			base, stop, ended := runHere(t, conn)
			for range 5 {
				awaitReady(t, base, http.StatusServiceUnavailable)
				_, body := health(t, base, "/readyz")
				require.Equal(t, "NATS refused a subscription of the service", body.Error)
				reconnect()
			}
			require.NoError(t, hub.Reload(t, config(granted.Subscribe)))
			reconnect()
			awaitReady(t, base, http.StatusOK)
			stop()
			require.NoError(t, testwait.Receive(t, "the service to stop", ended))
		})
	}
}

func TestTheServiceAnswersASendThatRunsWhenItIsStopped(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	base, stop, ended := runHere(t, conn)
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

func TestAStopOutlastsASendThatNoListenerAnswers(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	base, stop, ended := runHere(t, testnats.Connect(t, url))
	awaitReady(t, base, http.StatusOK)
	listener := newStandIn(t, url, silentFor("publish.silent"))
	running := newSession(t, url, sender, named("INFRA")).begin(t, sendOf(t, "publish.silent", named("INFRA"), nil))
	testwait.Receive(t, "the hand-over", listener.passes)
	stop()
	require.Equal(t, native.RoleSendOutcomeUnavailable, testwait.Receive(t, "the running send's answer", running).Outcome)
	require.NoError(t, testwait.Receive(t, "the service to stop", ended))
}

func TestSettings(t *testing.T) {
	t.Parallel()
	const scope = `{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0}`
	urls, token := "NATS_URLS=nats://a:4222, nats://b:4222", "NATS_SERVICE_TOKEN_FILE=/run/token"
	trusted := func(rows string) []string { return []string{urls, token, "ENVOY_ROLE_TRUSTED_SCOPES=" + rows} }
	values, err := ReadSettings(append(trusted(`[{"kind":"daemon","identity":"infra","scope":`+scope+`}]`), "ENVOY_ALLOW_REMOTE_NATS=1", "PATH=/bin"))
	require.NoError(t, err)
	require.Equal(t, []string{"nats://a:4222", "nats://b:4222"}, values.NATSURLs)
	require.Equal(t, ":9040", values.Listen)
	require.Equal(t, behind("daemon:infra", named("INFRA")), *values.Trusted.scopeOf(native.RoleServiceCaller{Kind: native.RoleCallerDaemon, Identity: "infra"}))
	require.Nil(t, values.Trusted.scopeOf(native.RoleServiceCaller{Kind: native.RoleCallerOperator, Identity: "infra"}))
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
	values, err = ReadSettings(trusted("[ " + row("daemon", "infra", otherLayout) + " ]"))
	require.NoError(t, err)
	require.Equal(t, behind("daemon:infra", named("INFRA")), *values.Trusted.scopeOf(native.RoleServiceCaller{Kind: native.RoleCallerDaemon, Identity: "infra"}))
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
		{"unknown field", "ENVOY_ROLE_TRUSTED_SCOPES", trusted(`[{"kind":"daemon","identity":"infra","scope":` + scope + `,"admin":true}]`)},
		{"no scope", "wants scope, read_only", trusted(`[{"kind":"daemon","identity":"infra"}]`)},
		{"scope that does not say read_only", "wants scope, read_only", trusted(`[` + row("daemon", "infra", strings.Replace(scope, `"read_only":false,`, "", 1)) + `]`)},
		{"unknown member of a scope", "ENVOY_ROLE_TRUSTED_SCOPES", trusted(`[` + row("daemon", "infra", strings.Replace(scope, `{`, `{"admin":true,`, 1)) + `]`)},
		{"scope that states on_behalf_of", "states on_behalf_of", trusted(`[` + row("daemon", "infra", strings.Replace(scope, `}`, `,"on_behalf_of":"person:secret@example.com"}`, 1)) + `]`)},
		{"unknown scope word", "scope is none of", trusted(`[` + row("daemon", "infra", strings.Replace(scope, "named", "root", 1)) + `]`)},
		{"daemon that its project's token does not name", `the daemon of project INFRA is named "infra"`, trusted(`[` + row("daemon", "legion-infra", scope) + `]`)},
		{"daemon of no one project", "names its one project", trusted(`[` + row("daemon", "infra", strings.Replace(scope, `"named","read_only":false,"approve_only":false,"projects":["INFRA"]`, `"all","read_only":false,"approve_only":false,"projects":[]`, 1)) + `]`)},
		{"daemon of every project", "a daemon's scope is named", trusted(`[` + row("daemon", "infra", strings.Replace(scope, `"named"`, `"all"`, 1)) + `]`)},
		{"session row", "ENVOY_ROLE_TRUSTED_SCOPES", trusted(`[` + row("session", "ses_a", scope) + `]`)},
		{"listener row", "ENVOY_ROLE_TRUSTED_SCOPES", trusted(`[` + row("listener", "a", scope) + `]`)},
		{"dispatch row", "ENVOY_ROLE_TRUSTED_SCOPES: row 1: take the row out: the auth service proves which dispatch sends",
			trusted(`[` + row("dispatch", "dispatch-a", `{"scope":"all","read_only":false,"approve_only":false,"projects":[],"binding_generation":0}`) + `]`)},
		{"identity of two tokens", "is no role service caller", trusted(`[` + row("daemon", "a.b", scope) + `]`)},
		{"one identity twice", "a second time", trusted(`[` + row("daemon", "infra", scope) + `,` + row("daemon", "infra", scope) + `]`)},
	} {
		_, err := ReadSettings(refused.environ)
		require.ErrorContains(t, err, refused.names, refused.name)
		require.NotContains(t, err.Error(), "secret", refused.name)
	}
}
