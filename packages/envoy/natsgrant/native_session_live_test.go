//go:build natslive

package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func grantedConnection(t *testing.T, uri, seed string, options ...natsgo.Option) (*natsgo.Conn, <-chan error) {
	t.Helper()
	errs := make(chan error, 16)
	conn, err := testnats.AwaitConnectSeed(t, uri, seed, append(options, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		select {
		case errs <- err:
		default:
		}
	}))...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn, errs
}

func nextMsg(t *testing.T, sub *natsgo.Subscription, what string) *natsgo.Msg {
	t.Helper()
	msg, err := sub.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err, "gave up waiting for %s", what)
	return msg
}

func arrives(t *testing.T, from, at *natsgo.Conn, subject string) bool {
	t.Helper()
	ctx := testnats.Context(t)
	sub, err := at.SubscribeSync(subject)
	require.NoError(t, err)
	require.NoError(t, at.FlushWithContext(ctx))
	require.NoError(t, from.Publish(subject, nil))
	require.NoError(t, from.FlushWithContext(ctx))
	require.NoError(t, at.FlushWithContext(ctx))
	arrived, _, err := sub.Pending()
	require.NoError(t, err)
	require.NoError(t, sub.Unsubscribe())
	if arrived == 0 {
		require.ErrorContains(t, from.LastError(), `Permissions Violation for Publish to "`+subject+`"`)
	}
	return arrived > 0
}

func hears(t *testing.T, at, from *natsgo.Conn, pattern string) bool {
	t.Helper()
	ctx := testnats.Context(t)
	heard := make(chan *natsgo.Msg, 1)
	sub, err := at.ChanSubscribe(pattern, heard)
	require.NoError(t, err)
	require.NoError(t, at.FlushWithContext(ctx))
	require.NoError(t, from.Publish(literal(pattern), nil))
	require.NoError(t, from.FlushWithContext(ctx))
	require.NoError(t, at.FlushWithContext(ctx))
	_ = sub.Unsubscribe()
	if len(heard) == 0 {
		require.ErrorContains(t, at.LastError(), `Permissions Violation for Subscription to "`+pattern+`"`)
	}
	return len(heard) > 0
}

func TestANativeSessionReachesItsOwnSubjectsAloneOnAServer(t *testing.T) {
	contextID, otherContext := strings.Repeat("a", 64), strings.Repeat("b", 64)
	grant, err := natsgrant.NativeSession("ses_a", contextID)
	require.NoError(t, err)
	own, anotherSession, anotherContext := ".session.ses_a."+contextID, ".session.ses_b."+contextID, ".session.ses_a."+otherContext

	var ownCalls, foreignCalls []string
	for _, verb := range []string{"heartbeat", "list", "mail", "receipt", "refuse", "read"} {
		call := "envoy.catchup.v1." + verb
		ownCalls = append(ownCalls, call+own)
		foreignCalls = append(foreignCalls, call+anotherSession, call+anotherContext, call+own+".x")
	}
	ownPublishes := slices.Concat(ownCalls, []string{
		"envoy.roles.v1.send" + own, "envoy.roles.v1.claim" + own,
		"_INBOX.x.ses_a.x", "agentstream.ses_a.frames", "envoy.acp.ses_a.up.x",
	})
	foreignPublishes := slices.Concat(foreignCalls, []string{
		"envoy.catchup.v1.delete" + own, "envoy.roles.v1.send" + anotherSession, "envoy.roles.v1.send" + anotherContext, "envoy.roles.v1.claim" + anotherSession, "envoy.roles.v1.claim" + anotherContext, "envoy.roles.v1.pass.send",
		"_INBOX_envoy" + own + ".catchup.x", "_INBOX_envoy" + own + ".roles.x", "_INBOX.x", "_INBOX.x.ses_b.x",
		"envoy.live" + own, "agentstream.ses_a.control", "agentstream.ses_b.frames", "notifications.envoy.deliver.ses_a", "$JS.API.x",
		"envoy.acp.ses_b.up.x", "envoy.acp.ses_a.open", "envoy.acp.ses_a.down.x",
	})
	for _, patterns := range storedByStream(t) {
		for _, pattern := range patterns {
			foreignPublishes = append(foreignPublishes, literal(pattern))
		}
	}
	slices.Sort(foreignPublishes)
	foreignPublishes = slices.Compact(foreignPublishes)
	ownSubscribes := []string{
		"_INBOX_envoy" + own + ".catchup.>", "_INBOX_envoy" + own + ".roles.>", "envoy.live" + own, "agentstream.ses_a.control",
		"envoy.acp.ses_a.open", "envoy.acp.ses_a.down.*",
	}
	foreignSubscribes := []string{
		"notifications.envoy.deliver.ses_a", "notifications.>", "_INBOX.>", "_INBOX_envoy" + own + ".>",
		"_INBOX_envoy.>", "_INBOX_envoy.session.*.*.catchup.>", "envoy.live.session.>",
		"_INBOX_envoy" + anotherSession + ".catchup.>", "_INBOX_envoy" + anotherContext + ".catchup.>",
		"_INBOX_envoy" + anotherSession + ".roles.>", "_INBOX_envoy" + anotherContext + ".roles.>",
		"envoy.live" + anotherSession, "envoy.live" + anotherContext, "envoy.catchup.v1.heartbeat" + own,
		"agentstream.ses_a.frames", "agentstream.ses_b.control", "agentstream.ses_b.frames",
		"envoy.acp.ses_b.open", "envoy.acp.ses_b.down.*", "envoy.acp.ses_a.up.*",
	}
	requireReach(t, grant, reach{
		own: own, calls: ownCalls, publishes: ownPublishes, subscribes: ownSubscribes,
		foreignPublishes: foreignPublishes, foreignSubscribes: foreignSubscribes,
	})
}

type reach struct {
	own                                 string
	calls, publishes, subscribes        []string
	foreignPublishes, foreignSubscribes []string
}

func requireReach(t *testing.T, grant natsgrant.Permissions, r reach) {
	t.Helper()
	for _, row := range []struct {
		name               string
		publish, subscribe []string
		reaches            bool
	}{
		{"as granted", grant.Publish, grant.Subscribe, false},
		{"control: a wider grant", slices.Concat(grant.Publish, r.foreignPublishes), slices.Concat(grant.Subscribe, r.foreignSubscribes), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			sessionSeed, sessionKey := testnats.User(t)
			serviceSeed, serviceKey := testnats.User(t)
			_, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(
				testnats.StaticUser{NKey: sessionKey, Publish: row.publish, Subscribe: row.subscribe},
				testnats.StaticUser{NKey: serviceKey, Publish: []string{">"}, Subscribe: []string{">"}},
			), nil, false)
			session, _ := grantedConnection(t, uri, sessionSeed)
			service, _ := grantedConnection(t, uri, serviceSeed)
			for _, subject := range r.publishes {
				require.True(t, arrives(t, session, service, subject), subject)
			}
			for _, subject := range r.foreignPublishes {
				require.Equal(t, row.reaches, arrives(t, session, service, subject), subject)
			}
			for _, pattern := range r.subscribes {
				require.True(t, hears(t, session, service, pattern), pattern)
			}
			for _, pattern := range r.foreignSubscribes {
				require.Equal(t, row.reaches, hears(t, session, service, pattern), pattern)
			}

			answers, err := session.SubscribeSync("_INBOX_envoy" + r.own + ".catchup.>")
			require.NoError(t, err)
			_, err = service.Subscribe("envoy.catchup.v1.*.session.*.*", func(msg *natsgo.Msg) { _ = msg.Respond([]byte("answer to " + msg.Subject)) })
			require.NoError(t, err)
			require.NoError(t, service.FlushWithContext(testnats.Context(t)))
			for _, call := range r.calls {
				require.NoError(t, session.PublishRequest(call, "_INBOX_envoy"+r.own+".catchup.1", nil))
				require.Equal(t, "answer to "+call, string(nextMsg(t, answers, "the answer to "+call).Data))
			}
		})
	}
}
