//go:build natslive

package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

func oneOf(pattern string) string { return strings.NewReplacer("*", "x", ">", "x").Replace(pattern) }

func arrive(t *testing.T, from, at *natsgo.Conn, subjects []string) (arrived []string) {
	t.Helper()
	ctx := testnats.Context(t)
	all, err := at.SubscribeSync(">")
	require.NoError(t, err)
	require.NoError(t, at.FlushWithContext(ctx))
	for _, subject := range subjects {
		require.NoError(t, from.Publish(subject, nil))
	}
	require.NoError(t, from.FlushWithContext(ctx))
	require.NoError(t, at.FlushWithContext(ctx))
	for {
		if waiting, _, err := all.Pending(); err != nil || waiting == 0 {
			require.NoError(t, err)
			require.NoError(t, all.Unsubscribe())
			return arrived
		}
		msg, err := all.NextMsgWithContext(ctx)
		require.NoError(t, err)
		arrived = append(arrived, msg.Subject)
	}
}

func hear(t *testing.T, at, from *natsgo.Conn, patterns []string) (heard []string) {
	t.Helper()
	ctx := testnats.Context(t)
	for _, pattern := range patterns {
		sub, err := at.SubscribeSync(pattern)
		require.NoError(t, err)
		require.NoError(t, at.FlushWithContext(ctx))
		require.NoError(t, from.Publish(oneOf(pattern), nil))
		require.NoError(t, from.FlushWithContext(ctx))
		require.NoError(t, at.FlushWithContext(ctx))
		if waiting, _, err := sub.Pending(); err == nil && waiting > 0 {
			heard = append(heard, pattern)
		}
		_ = sub.Unsubscribe()
	}
	return heard
}

func TestANativeSessionReachesItsOwnSubjectsAloneOnAServer(t *testing.T) {
	contextID, otherContext := strings.Repeat("a", 64), strings.Repeat("b", 64)
	grant, err := natsgrant.NativeSession("ses_a", contextID)
	require.NoError(t, err)
	own, anotherSession, anotherContext := ".session.ses_a."+contextID, ".session.ses_b."+contextID, ".session.ses_a."+otherContext

	ownPublishes := []string{
		"envoy.catchup.v1.heartbeat" + own, "envoy.roles.v1.send" + own, "envoy.roles.v1.claim" + own,
		"_INBOX.x.ses_a.x", "agentstream.ses_a.frames",
	}
	foreignPublishes := []string{
		"envoy.catchup.v1.heartbeat" + anotherSession, "envoy.catchup.v1.heartbeat" + anotherContext, "envoy.catchup.v1.heartbeat" + own + ".x",
		"envoy.catchup.v1.mail" + own, "envoy.roles.v1.claim" + anotherSession, "envoy.roles.v1.claim" + anotherContext, "envoy.roles.v1.pass.send",
		"_INBOX_envoy" + own + ".catchup.x", "_INBOX_envoy" + own + ".roles.x", "_INBOX.x", "_INBOX.x.ses_b.x",
		"envoy.live" + own, "agentstream.ses_a.control", "agentstream.ses_b.frames", "notifications.envoy.deliver.ses_a", "$JS.API.x",
	}
	for _, patterns := range storedSubjects(t) {
		for _, pattern := range patterns {
			foreignPublishes = append(foreignPublishes, oneOf(pattern))
		}
	}
	slices.Sort(foreignPublishes)
	foreignPublishes = slices.Compact(foreignPublishes)
	ownSubscribes := []string{"_INBOX_envoy" + own + ".catchup.>", "_INBOX_envoy" + own + ".roles.>", "envoy.live" + own, "agentstream.ses_a.control"}
	foreignSubscribes := []string{
		"notifications.envoy.deliver.ses_a", "notifications.>", "_INBOX.>", "_INBOX_envoy" + own + ".>",
		"_INBOX_envoy" + anotherSession + ".catchup.>", "_INBOX_envoy" + anotherContext + ".catchup.>",
		"envoy.live" + anotherSession, "envoy.live" + anotherContext, "envoy.catchup.v1.heartbeat" + own,
		"agentstream.ses_a.frames", "agentstream.ses_b.control",
	}
	everyPublish, everySubscribe := slices.Concat(ownPublishes, foreignPublishes), slices.Concat(ownSubscribes, foreignSubscribes)
	for _, row := range []struct {
		name                   string
		publish, subscribe     []string
		wantArrived, wantHeard []string
	}{
		{"as granted", grant.Publish, grant.Subscribe, ownPublishes, ownSubscribes},
		{"control: a wider grant", slices.Concat(grant.Publish, foreignPublishes), slices.Concat(grant.Subscribe, foreignSubscribes), everyPublish, everySubscribe},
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
			require.ElementsMatch(t, row.wantArrived, arrive(t, session, service, everyPublish))
			require.ElementsMatch(t, row.wantHeard, hear(t, session, service, everySubscribe))

			answers, err := session.SubscribeSync("_INBOX_envoy" + own + ".catchup.>")
			require.NoError(t, err)
			_, err = service.Subscribe("envoy.catchup.v1.heartbeat.session.*.*", func(msg *natsgo.Msg) { _ = msg.Respond(msg.Data) })
			require.NoError(t, err)
			require.NoError(t, service.FlushWithContext(testnats.Context(t)))
			require.NoError(t, session.PublishRequest("envoy.catchup.v1.heartbeat"+own, "_INBOX_envoy"+own+".catchup.1", []byte("alive")))
			require.Equal(t, "alive", string(nextMsg(t, answers, "the answer to its heartbeat").Data))
		})
	}
}
