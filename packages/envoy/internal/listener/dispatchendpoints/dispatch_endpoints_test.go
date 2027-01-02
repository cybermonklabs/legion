package dispatchendpoints

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listener/dispatchendpointstest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/programcalls"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

type endpointsRig struct {
	served *Endpoints
	series Series
	clock  *clocktest.Fake
	logs   logtest.Buffer
}

func startEndpoints(t *testing.T, client *bus.Client, answers Answers) *endpointsRig {
	t.Helper()
	rig := &endpointsRig{series: NewSeries(metrics.New()), clock: clocktest.New(time.Now())}
	served, err := New(answers, client, rig.clock, dispatchendpointstest.Machine, rig.series, logging.NewWithWriter(dispatchendpointstest.Machine, &rig.logs))
	require.NoError(t, err)
	rig.served = served
	served.Start()
	t.Cleanup(func() {
		if !served.stopped.Load() {
			served.Stop(testwait.Context(t))
		}
	})
	return rig
}

func (rig *endpointsRig) counted(endpoint, outcome string) int64 {
	var total int64
	for _, sample := range rig.series.requests.Samples() {
		if slices.Equal(sample.Labels, endpointLabels(endpoint, outcome)) {
			total += sample.Value
		}
	}
	return total
}

func endpointsClient(t *testing.T, url string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	client, err := bus.Connect([]string{url}, options...)
	require.NoError(t, err)
	t.Cleanup(client.Close)
	return client
}

func servedEndpoints(t *testing.T, answers Answers) (*endpointsRig, *nats.Conn) {
	t.Helper()
	url := testnats.URL(t)
	rig := startEndpoints(t, endpointsClient(t, url), answers)
	testwait.Eventually(t, "the server to hold each endpoint's subscription", rig.served.Serves)
	conn := testnats.Connect(t, url, nats.CustomInboxPrefix(natsgrant.DispatchEndpointsReplyPrefix(dispatchendpointstest.Machine)))
	t.Cleanup(conn.Close)
	return rig, conn
}

func requireUnavailable(t *testing.T, got dispatchendpointstest.Answer, reason string) {
	t.Helper()
	require.Equal(t, listenerwire.DispatchOutcomeUnavailable, got.Outcome)
	require.Equal(t, reason, got.Reason)
	require.NotEmpty(t, got.Error)
	require.EqualValues(t, listenerwire.DispatchRetryAfterMs, got.RetryAfterMs)
}

func TestARequestWhoseReplyIsNotDispatchsIsDropped(t *testing.T) {
	t.Parallel()
	const roles = native.DispatchEndpointSessionsRoles
	var asked atomic.Int64
	rig, conn := servedEndpoints(t, dispatchendpointstest.Answerer(func(ctx context.Context, endpoint string, request []byte) (string, any, *programcalls.DispatchRefusal) {
		asked.Add(1)
		return dispatchendpointstest.NoRoles(ctx, endpoint, request)
	}))
	prefix := natsgrant.DispatchReplyPrefix(dispatchendpointstest.Machine)
	foreign := []string{nats.InboxPrefix + "x", prefix + ".outbox.x", prefix + ".endpointsx.x"}
	var answers []*nats.Subscription
	for _, reply := range foreign {
		answered, err := conn.SubscribeSync(reply)
		require.NoError(t, err)
		answers = append(answers, answered)
		require.NoError(t, conn.PublishRequest(dispatchendpointstest.Subject(t, roles), reply, dispatchendpointstest.Body(t, nil)))
	}
	require.NoError(t, conn.Publish(dispatchendpointstest.Subject(t, roles), dispatchendpointstest.Body(t, nil)))
	testwait.Eventually(t, "each request with a foreign reply to be counted as dropped", func() bool {
		return rig.counted(roles, dispatchEndpointDropped) == int64(len(foreign)+1)
	})
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	for index, answered := range answers {
		held, _, err := answered.Pending()
		require.NoError(t, err)
		require.Zero(t, held, "a request with the reply %s is answered", foreign[index])
	}
	require.Zero(t, asked.Load(), "a dropped request reached its duty")

	require.Equal(t, listenerwire.DispatchOutcomeRoles, dispatchendpointstest.Ask(t, conn, roles, nil).Outcome)
	require.EqualValues(t, 1, rig.counted(roles, listenerwire.DispatchOutcomeRoles))
}

func TestARequestPastTheBoundIsRefusedAsBusy(t *testing.T) {
	t.Parallel()
	const resolve, roles = native.DispatchEndpointSendsResolve, native.DispatchEndpointSessionsRoles
	entered, released := make(chan struct{}, dispatchEndpointsInFlight), make(chan struct{})
	rig, conn := servedEndpoints(t, dispatchendpointstest.Answerer(func(ctx context.Context, endpoint string, request []byte) (string, any, *programcalls.DispatchRefusal) {
		if endpoint == resolve {
			entered <- struct{}{}
			<-released
		}
		return dispatchendpointstest.NoRoles(ctx, endpoint, request)
	}))
	reply, answers := natsgrant.DispatchEndpointsReplyPrefix(dispatchendpointstest.Machine)+".held", make(chan *nats.Msg, dispatchEndpointsInFlight)
	_, err := conn.ChanSubscribe(reply, answers)
	require.NoError(t, err)
	for range dispatchEndpointsInFlight {
		require.NoError(t, conn.PublishRequest(dispatchendpointstest.Subject(t, resolve), reply, dispatchendpointstest.Body(t, nil)))
	}
	for index := range dispatchEndpointsInFlight {
		testwait.Receive(t, fmt.Sprintf("request %d of %d to reach its duty", index+1, dispatchEndpointsInFlight), entered)
	}

	requireUnavailable(t, dispatchendpointstest.Ask(t, conn, roles, map[string]any{"session_id": "ses_busy"}), listenerwire.DispatchUnavailableBusy)

	testwait.Eventually(t, "the refusal in the log", func() bool {
		return len(parttest.Lines(rig.logs.String(), "listener answered a request to an endpoint for Dispatch", map[string]any{
			"endpoint": roles, "session_id": "ses_busy", "reason": listenerwire.DispatchUnavailableBusy,
		})) == 1
	})
	close(released)
	for index := range dispatchEndpointsInFlight {
		answer := testwait.Receive(t, fmt.Sprintf("the answer of held request %d", index+1), answers)
		require.Equal(t, listenerwire.DispatchOutcomeRoles, dispatchendpointstest.ReadAnswer(t, answer).Outcome)
	}
	testwait.Eventually(t, "the held requests to end", func() bool { return len(rig.served.inFlight) == 0 })
	require.Equal(t, listenerwire.DispatchOutcomeRoles, dispatchendpointstest.Ask(t, conn, roles, nil).Outcome)
}

func TestAStopWithNoTimeLeftAnswersTheRequestsThatItTookAsBusy(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	client := endpointsClient(t, url)
	rig := startEndpoints(t, client, dispatchendpointstest.Answerer(dispatchendpointstest.NoRoles))
	testwait.Eventually(t, "the server to hold each endpoint's subscription", rig.served.Serves)
	over, end := context.WithCancel(t.Context())
	end()
	rig.served.Stop(over)
	require.False(t, rig.served.Serves())
	taken, err := client.Connection().SubscribeSync("envoy.taken.before.the.stop")
	require.NoError(t, err)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	for _, endpoint := range native.DispatchEndpoints() {
		reply := natsgrant.DispatchEndpointsReplyPrefix(dispatchendpointstest.Machine) + ".late." + endpoint
		answers, err := conn.SubscribeSync(reply)
		require.NoError(t, err)
		require.NoError(t, conn.FlushWithContext(testnats.Context(t)))

		rig.served.take(&nats.Msg{Sub: taken, Subject: dispatchendpointstest.Subject(t, endpoint), Reply: reply, Data: dispatchendpointstest.Body(t, nil)})

		answer, err := answers.NextMsgWithContext(testnats.Context(t))
		require.NoError(t, err)
		requireUnavailable(t, dispatchendpointstest.ReadAnswer(t, answer), listenerwire.DispatchUnavailableBusy)
	}
}

func TestAPanicEndsItsRequestAlone(t *testing.T) {
	t.Parallel()
	const resolve, words = native.DispatchEndpointSendsResolve, "the words of this message"
	rig, conn := servedEndpoints(t, dispatchendpointstest.Answerer(func(ctx context.Context, endpoint string, request []byte) (string, any, *programcalls.DispatchRefusal) {
		if endpoint == resolve {
			panic(words)
		}
		return dispatchendpointstest.NoRoles(ctx, endpoint, request)
	}))

	acted := dispatchendpointstest.Ask(t, conn, resolve, map[string]any{"read_only": false, "session_id": "ses_panicked"})
	read := dispatchendpointstest.Ask(t, conn, resolve, map[string]any{"read_only": listenerwire.ResolveReadSend, "session_id": "ses_read"})

	requireUnavailable(t, acted, listenerwire.DispatchUnavailableMaybeStored)
	requireUnavailable(t, read, listenerwire.DispatchUnavailableFailed)
	testwait.Eventually(t, "the panicked requests to end", func() bool { return len(rig.served.inFlight) == 0 })
	logs := rig.logs.String()
	lines := parttest.Lines(logs, "listener panicked on a request to an endpoint for Dispatch", map[string]any{"level": "ERROR", "endpoint": resolve, "session_id": "ses_panicked"})
	require.Len(t, lines, 1)
	require.Contains(t, lines[0]["stack"], "AnswerDispatch")
	require.NotContains(t, logs+acted.Error, words, "a text of the request")
	require.Equal(t, listenerwire.DispatchOutcomeRoles, dispatchendpointstest.Ask(t, conn, native.DispatchEndpointSessionsRoles, nil).Outcome)
}

func endpointsGrant(t *testing.T, kind string, family natsgrant.FamilyGrant) natsgrant.Permissions {
	t.Helper()
	entry, err := natsgrant.ListenerEntry(kind, dispatchendpointstest.Machine, natslayout.StoreAccountWords(), true)
	require.NoError(t, err)
	return natsgrant.FamilyDeny(entry, family)
}

func TestARefusedSubscriptionForDispatchIsTriedAgain(t *testing.T) {
	t.Parallel()
	whole := endpointsGrant(t, natsgrant.KindDispatchListener, natsgrant.FamilyGrantDispatchListener)
	refusing := whole
	refusing.Subscribe = slices.DeleteFunc(slices.Clone(whole.Subscribe), func(entry string) bool {
		return strings.HasSuffix(entry, " "+bus.DispatchEndpointsQueue)
	})
	require.Len(t, refusing.Subscribe, len(whole.Subscribe)-len(native.DispatchEndpoints()))
	seed, public := testnats.User(t)
	user := func(grant natsgrant.Permissions) testnats.GrantedUser {
		return testnats.GrantedUser{Public: public, Grant: parttest.ServerGrant(grant)}
	}
	server := testnats.StartGranted(t, user(refusing))
	rig := startEndpoints(t, endpointsClient(t, server.URL(), bus.WithEnvironment(testnats.SeedOnly(seed))), dispatchendpointstest.Answerer(dispatchendpointstest.NoRoles))
	testwait.Eventually(t, "the refusal in the log", func() bool {
		return len(parttest.Lines(rig.logs.String(), "listener holds no subscription to an endpoint for Dispatch; it subscribes again", nil)) > 0
	})
	require.False(t, rig.served.Serves())

	rig.clock.AwaitArmedAt(t, "the pause before the next try", rig.clock.Now().Add(dispatchEndpointsRenewInterval))
	server.Regrant(t, user(whole))
	rig.clock.Advance(dispatchEndpointsRenewInterval)

	testwait.Eventually(t, "the server to hold each endpoint's subscription", rig.served.Serves)
	conn := testnats.Connect(t, server.AdminURL, nats.CustomInboxPrefix(natsgrant.DispatchEndpointsReplyPrefix(dispatchendpointstest.Machine)))
	t.Cleanup(conn.Close)
	require.Equal(t, listenerwire.DispatchOutcomeRoles, dispatchendpointstest.Ask(t, conn, native.DispatchEndpointSessionsRoles, nil).Outcome)
}
