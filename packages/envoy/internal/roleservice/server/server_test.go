package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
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
	go func() { ended <- Run(ctx, values, func() {}, slog.New(slog.NewJSONHandler(logs, nil))) }()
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
	base, _, _ := runShifts(t, inMemory(proxy.URL(), roleservice.SideListener))
	awaitReady(t, base, http.StatusServiceUnavailable)
	code, body := health(t, base, "/healthz")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, listenerwire.HealthDegraded, body.Status)
	require.NotEmpty(t, body.Error)
	proxy.Restore()
	awaitReady(t, base, http.StatusOK)
	session := newSession(t, url, sender, named("INFRA"))
	alone := session.send(t, sendOf(t, "publish.no-listener", named("INFRA"), nil))
	require.Equal(t, native.RoleSendOutcomeUnavailable, alone.Outcome, "a service with no listener is ready and says so")
	newStandIn(t, url, accepted())
	require.Equal(t, native.RoleSendOutcomeDelivered, session.send(t, sendOf(t, "publish.before", named("INFRA"), nil)).Outcome)
	proxy.Cut()
	awaitReady(t, base, http.StatusServiceUnavailable)
	admin, sends := testnats.Connect(t, url), native.RoleServicePrefix+native.RoleSendVerb+".x"
	t.Logf("at the first look the hub still listed of the cut connections: %v", testnats.Subscriptions(t, admin, sends))
	testnats.AwaitNoSubscription(t, admin, sends)
	proxy.Restore()
	awaitReady(t, base, http.StatusOK)
	require.Equal(t, native.RoleSendOutcomeDelivered, session.send(t, sendOf(t, "publish.after", named("INFRA"), nil)).Outcome)
}

func startCallout(t *testing.T, tokens map[string]string, options ...testnatscallout.Option) *testnatscallout.Hub {
	t.Helper()
	const account = "system:serviceaccount:example-ns:"
	var entries []string
	known := map[string]bool{}
	for entry, token := range tokens {
		entries, known[token] = append(entries, entry+"="+account+token), true
	}
	issued := time.Now()
	return testnatscallout.Start(t, strings.Join(entries, " "), func(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
		if !known[raw] {
			return "", false, time.Time{}, time.Time{}, errors.New("unknown token")
		}
		return account + raw, false, issued, issued.Add(time.Hour), nil
	}, options...)
}

// The auth service gives the end of a login by the hub's time, so its own clock does not matter.
func TestAClockOfTheAuthServiceThatRunsAheadKeepsTheServiceReady(t *testing.T) {
	t.Parallel()
	for _, ahead := range []time.Duration{0, time.Minute} {
		t.Run(ahead.String()+" ahead", func(t *testing.T) {
			t.Parallel()
			issued := time.Now()
			hub := testnatscallout.Start(t, "role-service/-/*=system:serviceaccount:example-ns:service", func(context.Context, string) (string, bool, time.Time, time.Time, error) {
				return "system:serviceaccount:example-ns:service", false, issued, issued.Add(time.Hour), nil
			}, func(_ testing.TB, deps *natscallout.Deps) {
				deps.Now = func() time.Time { return time.Now().Add(ahead) }
			})
			shifts := inMemory(hub.URL(), roleservice.SideService)
			dial := func() (*nats.Conn, error) {
				return nats.Connect(hub.URL(), nats.UserInfo("role-service", "service"), nats.CustomInboxPrefix(natsgrant.RoleServiceInbox), nats.NoReconnect())
			}
			shifts.Calls, shifts.Stores, shifts.Left = dial, dial, loginLeft
			base, _, _ := runShifts(t, shifts)
			said := testwait.Until(t, "/readyz to answer", func() (string, bool) {
				code, body := health(t, base, "/readyz")
				return body.Error, code == http.StatusOK || strings.Contains(body.Error, "the hub ends the connection")
			})
			if said != "" {
				t.Errorf("the service says %q, want that it is ready", said)
			}
		})
	}
}

func TestAConnectionThatTheHubEndsTooLateIsRefused(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	var ends atomic.Int64
	hub := testnats.Connect(t, url)
	if _, err := hub.Subscribe("the.login", func(m *nats.Msg) {
		_ = m.Respond(fmt.Appendf(nil, `{"data":{"expires":%d}}`, ends.Load()))
	}); err != nil {
		t.Fatal(err)
	}
	if err := hub.Flush(); err != nil {
		t.Fatal(err)
	}
	relay := testnats.StartUnansweredRelayOn(t, url, natsgrant.LoginSubject)
	relay.Misdirect(0, 5, "the.login")
	conn := testnats.Connect(t, relay.URL())
	const never = 0
	for left, taken := range map[time.Duration]bool{time.Minute: true, 10 * time.Minute: true, 10*time.Minute + time.Millisecond: false, 15 * time.Minute: false, never: false} {
		ends.Store(int64(left))
		got, err := loginLeft(testwait.Context(t), conn)
		if (err == nil) != taken || taken && got != left {
			t.Errorf("a connection that ends after %v is taken: %t with %v left (%v), want %t", left, err == nil, got, err, taken)
		}
	}
	if relay.Sent() != 5 {
		t.Errorf("the stand-in for the hub was asked %d times, want 5", relay.Sent())
	}
}

func TestASendThatRunsWhileTheNextShiftFollowsIsAnswered(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	dials := make(chan *nats.Conn, 64)
	shifts := inMemory(url, roleservice.SideListener)
	shifts.Left = leaves(4 * time.Second)
	shifts.Calls = func() (*nats.Conn, error) {
		conn, err := nats.Connect(url, nats.NoReconnect())
		if err == nil {
			dials <- conn
		}
		return conn, err
	}
	base, stop, ended := runShifts(t, shifts)
	awaitReady(t, base, http.StatusOK)
	held, answer := make(chan struct{}), accepted()
	release := sync.OnceFunc(func() { close(held) })
	defer release()
	listener := newStandIn(t, url, func(request native.RolePassRequest) *native.RolePassAnswer {
		<-held
		return answer(request)
	})
	first := testwait.Receive(t, "the first connection", dials)
	running := newSession(t, url, sender, named("INFRA")).begin(t, sendOf(t, "publish.running", named("INFRA"), nil))
	testwait.Receive(t, "the hand-over", listener.passes)
	second := testwait.Receive(t, "the next connection", dials)
	testwait.Eventually(t, "the next shift to take the requests", func() bool { return second.NumSubscriptions() > 1 })
	require.Equal(t, nats.CONNECTED, first.Status(), "the first connection stays open while a send runs")
	release()
	require.Equal(t, native.RoleSendOutcomeDelivered, testwait.Receive(t, "the running send's answer", running).Outcome)
	testwait.Eventually(t, "the first connection to be closed", first.IsClosed)
	stop()
	require.NoError(t, testwait.Receive(t, "the service to stop", ended))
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

func TestTheServiceSignsInOnceItsTokenIsThereAndNamesTheStoreItMisses(t *testing.T) {
	t.Parallel()
	hub := startCallout(t, map[string]string{"role-service/-/*": "service", "role-storage/-/*": "service"})
	token := filepath.Join(t.TempDir(), "token")
	base, _ := startServerAs(t, hub.URL(), token)
	awaitReady(t, base, http.StatusServiceUnavailable)
	require.NoError(t, os.WriteFile(token, []byte("service"), 0o600))
	testwait.Until(t, "/readyz to name the store", func() (string, bool) {
		_, body := health(t, base, "/readyz")
		return body.Error, strings.Contains(body.Error, "open bucket "+bus.RoleLeasesBucket)
	})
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
	values, err := ReadSettings([]string{"NATS_URLS=" + url, "NATS_SERVICE_TOKEN_FILE=" + filepath.Join(t.TempDir(), "token")})
	require.NoError(t, err)
	shifts := inMemory(url, roleservice.SideListener)
	shifts.Trusted = values.Trusted
	base, _, _ := runShifts(t, shifts)
	awaitReady(t, base, http.StatusOK)
	newStandIn(t, url, accepted())
	dispatch := newCaller(t, url, native.RoleCallerDispatch, "dispatch-a", "")
	fields := map[string]any{"source": "dispatch", "source_session": nil}
	require.Equal(t, native.RoleSendOutcomeDelivered, dispatch.send(t, sendOf(t, "publish.dispatch", behind("dispatch:dispatch-a", everyProject()), fields)).Outcome)
	require.Equal(t, native.RoleSendRefusalForbiddenCaller, dispatch.send(t, sendOf(t, "publish.narrow", behind("dispatch:dispatch-a", named("INFRA")), fields)).Reason)
}

func runShifts(t *testing.T, shifts *Shifts) (base string, stop context.CancelFunc, ended <-chan error) {
	t.Helper()
	return runShiftsLogging(t, shifts, slog.New(slog.DiscardHandler))
}

func runShiftsLogging(t *testing.T, shifts *Shifts, logger *slog.Logger) (base string, stop context.CancelFunc, ended <-chan error) {
	t.Helper()
	address, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- RunOn(ctx, address, shifts, func() {}, logger) }()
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
			dials := make(chan *nats.Conn, 64)
			shifts := inMemory(url, roleservice.SideListener)
			shifts.Stores = func() (*nats.Conn, error) {
				return nats.Connect(url, testnats.SeedOption(t, seed), nats.CustomInboxPrefix(natsgrant.RoleServiceInbox), nats.NoReconnect())
			}
			shifts.Calls = func() (*nats.Conn, error) {
				conn, err := shifts.Stores()
				if err == nil {
					dials <- conn
				}
				return conn, err
			}
			base, stop, ended := runShifts(t, shifts)
			for range 3 {
				testwait.Eventually(t, "the service to say that NATS refused it", func() bool {
					status, body := health(t, base, "/readyz")
					return status == http.StatusServiceUnavailable && body.Error == "NATS refused a subscription of the service"
				})
				testwait.Receive(t, "a connection", dials).Close()
			}
			require.NoError(t, hub.Reload(t, config(granted.Subscribe)))
			testwait.Receive(t, "the last connection with the old rights", dials).Close()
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
	shifts := inMemory(url, roleservice.SideListener)
	shifts.Calls = func() (*nats.Conn, error) { return conn, nil }
	base, stop, ended := runShifts(t, shifts)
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
	endpoint := shifts.on.Load().endpoint
	stop()
	awaitReady(t, base, http.StatusServiceUnavailable)
	forged := encoded(t, sendOf(t, "publish.new", everyProject(), nil))
	testwait.Until(t, "a new send to find this process gone", func() (error, bool) {
		_, err := session.ask(t, forged)
		return err, errors.Is(err, nats.ErrNoResponders)
	})
	waitsForSends(t, endpoint, ended)
	require.Equal(t, nats.CONNECTED, conn.Status(), "the connection stays open while a send runs")
	release()
	require.Equal(t, native.RoleSendOutcomeDelivered, testwait.Receive(t, "the running send's answer", running).Outcome)
	require.NoError(t, testwait.Receive(t, "the service to stop", ended))
	require.Equal(t, nats.CLOSED, conn.Status())
}

func TestAStopOutlastsASendThatNoListenerAnswers(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	base, stop, ended := runShifts(t, inMemory(url, roleservice.SideListener))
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
	urls, token := "NATS_URLS=nats://127.0.0.1:4222, nats://localhost:4223", "NATS_SERVICE_TOKEN_FILE=/run/token"
	trusted := func(rows string) []string { return []string{urls, token, "ENVOY_ROLE_TRUSTED_SCOPES=" + rows} }
	values, err := ReadSettings(append(trusted(`[{"kind":"daemon","identity":"infra","scope":`+scope+`}]`), "ENVOY_ALLOW_REMOTE_NATS=1", "PATH=/bin"))
	require.NoError(t, err)
	require.Equal(t, []string{"nats://127.0.0.1:4222", "nats://localhost:4223"}, values.NATSURLs)
	require.Equal(t, ":9040", values.Listen)
	require.Equal(t, behind("daemon:infra", named("INFRA")), *values.Trusted.scopeOf(native.RoleServiceCaller{Kind: native.RoleCallerDaemon, Identity: "infra"}))
	require.Nil(t, values.Trusted.scopeOf(native.RoleServiceCaller{Kind: native.RoleCallerOperator, Identity: "infra"}))
	_, err = ReadSettings([]string{"NATS_URLS=nats://a:4222", token, "ENVOY_ALLOW_REMOTE_NATS=1"})
	require.NoError(t, err)
	require.Zero(t, values.Limit, "no setting is no limit")
	require.Empty(t, values.NativeNATSURLs, "no setting is one set of servers")
	newServers := func(urls string) []string {
		return []string{"NATS_URLS=nats://127.0.0.1:4222,nats://localhost:4223", token, "NATIVE_NATS_URLS=" + urls}
	}
	values, err = ReadSettings(newServers(" "))
	require.NoError(t, err)
	require.Empty(t, values.NativeNATSURLs, "an empty setting is one set of servers")
	values, err = ReadSettings(newServers(" nats://127.0.0.1:4224, , nats://127.0.0.2:4222"))
	require.NoError(t, err)
	require.Equal(t, []string{"nats://127.0.0.1:4222", "nats://localhost:4223"}, values.NATSURLs)
	require.Equal(t, []string{"nats://127.0.0.1:4224", "nats://127.0.0.2:4222"}, values.NativeNATSURLs)
	_, err = ReadSettings([]string{urls, "NATS_SERVICE_GOOGLE_AUDIENCE=envoy-nats", "ENVOY_ROLE_LISTEN_ADDR=127.0.0.1:1"})
	require.NoError(t, err)
	limited := func(settings ...string) []string { return append([]string{urls, token}, settings...) }
	values, err = ReadSettings(limited("ENVOY_SENDER_MESSAGES_PER_MINUTE=120"))
	require.NoError(t, err)
	require.Equal(t, ratelimit.Limit{Every: 500 * time.Millisecond, Burst: 120}, values.Limit)
	values, err = ReadSettings(limited("ENVOY_SENDER_MESSAGES_PER_MINUTE=120", "ENVOY_SENDER_MESSAGE_BURST=7"))
	require.NoError(t, err)
	require.Equal(t, 7, values.Limit.Burst)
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
		{"server on another machine", "entry 2 is on another machine, which wants ENVOY_ALLOW_REMOTE_NATS=1", []string{"NATS_URLS=nats://localhost:4222,nats://a:4222", token}},
		{"new servers that name none", "NATIVE_NATS_URLS is set and names no server", newServers(" , ")},
		{"new server that cannot be read", "NATIVE_NATS_URLS entry 2: ", newServers("nats://127.0.0.1:4224,nats://user:secret/tail@a:1")},
		{"credential in a new server", "NATIVE_NATS_URLS holds a credential", newServers("nats://user:secret@127.0.0.1:4224")},
		{"new server on another machine", "NATIVE_NATS_URLS entry 2 is on another machine, which wants ENVOY_ALLOW_REMOTE_NATS=1", newServers("nats://localhost:4224,nats://a:4222")},
		{"server of both sets", "NATIVE_NATS_URLS entry 2 is an address of NATS_URLS too", newServers("nats://127.0.0.1:4224,nats://127.0.0.1:4222")},
		{"server of both sets, here without its scheme", "NATIVE_NATS_URLS entry 1 is an address of NATS_URLS too", newServers("127.0.0.1:4222")},
		{"server of both sets, here without its port", "NATIVE_NATS_URLS entry 1 is an address of NATS_URLS too", newServers("nats://127.0.0.1")},
		{"server of both sets, here with a path", "NATIVE_NATS_URLS entry 1 is an address of NATS_URLS too", newServers("tls://127.0.0.1:4222/")},
		{"server of both sets, here in the longer form", "NATIVE_NATS_URLS entry 1 is an address of NATS_URLS too", newServers("nats://[::ffff:7f00:1]:4222")},
		{"server of both sets, here by its name", "NATIVE_NATS_URLS entry 1 is an address of NATS_URLS too", newServers("nats://LocalHost.:4222")},
		{"server of both sets, here by its number", "NATIVE_NATS_URLS entry 1 is an address of NATS_URLS too", newServers("nats://127.0.0.1:4223")},
		{"websocket server of both sets", "NATIVE_NATS_URLS entry 2 is an address of NATS_URLS too",
			[]string{"NATS_URLS=wss://a,b", token, "ENVOY_ALLOW_REMOTE_NATS=1", "NATIVE_NATS_URLS=wss://c,B.:443"}},
		{"no credential", "NATS_SERVICE_TOKEN_FILE", []string{urls}},
		{"two credentials", "NATS_SERVICE_GOOGLE_AUDIENCE", []string{urls, token, "NATS_SERVICE_GOOGLE_AUDIENCE=envoy-nats"}},
		{"address with no port", "ENVOY_ROLE_LISTEN_ADDR", []string{urls, token, "ENVOY_ROLE_LISTEN_ADDR=localhost"}},
		{"port 0", "ENVOY_ROLE_LISTEN_ADDR", []string{urls, token, "ENVOY_ROLE_LISTEN_ADDR=:0"}},
		{"rate below 0", "ENVOY_SENDER_MESSAGES_PER_MINUTE", limited("ENVOY_SENDER_MESSAGES_PER_MINUTE=-1")},
		{"rate that the listener refuses", "ENVOY_SENDER_MESSAGES_PER_MINUTE", limited("ENVOY_SENDER_MESSAGES_PER_MINUTE=60001")},
		{"burst of nothing", "ENVOY_SENDER_MESSAGE_BURST", limited("ENVOY_SENDER_MESSAGES_PER_MINUTE=1", "ENVOY_SENDER_MESSAGE_BURST=0")},
		{"burst without a rate", "ENVOY_SENDER_MESSAGE_BURST", limited("ENVOY_SENDER_MESSAGE_BURST=5")},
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
