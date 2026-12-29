//go:build unix

package natsgrant_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	nats "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

func protectedServerBody(t *testing.T, value any) []byte {
	t.Helper()
	if value == nil {
		return nil
	}
	if text, ok := value.(string); ok {
		return []byte(text)
	}
	body, err := json.Marshal(value)
	require.NoError(t, err)
	return body
}

func protectedServerRequest(t *testing.T, conn *nats.Conn, subject string, value any) *nats.Msg {
	t.Helper()
	body := protectedServerBody(t, value)
	msg, err := conn.RequestWithContext(testnats.Context(t), subject, body)
	require.NoError(t, err, "%s", subject)
	return msg
}

func protectedServerAPI(t *testing.T, conn *nats.Conn, subject string, value any) map[string]json.RawMessage {
	t.Helper()
	msg := protectedServerRequest(t, conn, subject, value)
	var answer map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(msg.Data, &answer), "%s: %s", subject, msg.Data)
	require.Empty(t, answer["error"], "%s: %s", subject, msg.Data)
	return answer
}

func protectedServerRefused(t *testing.T, conn *nats.Conn, errs <-chan error, subject string, value any) {
	t.Helper()
	body := protectedServerBody(t, value)
	inbox := conn.NewInbox()
	replies := make(chan *nats.Msg, 1)
	sub, err := conn.ChanSubscribe(inbox, replies)
	require.NoError(t, err)
	defer sub.Unsubscribe()
	require.NoError(t, conn.PublishRequest(subject, inbox, body))
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	ctx := testwait.Context(t)
	for {
		select {
		case err := <-errs:
			require.ErrorIs(t, err, nats.ErrPermissionViolation)
			require.Contains(t, err.Error(), `Publish to "`+subject+`"`)
			return
		case reply := <-replies:
			t.Fatalf("%s was answered instead of refused: %s %s", subject, reply.Header, reply.Data)
		case <-ctx.Done():
			t.Fatalf("no permission refusal for %s: %v", subject, ctx.Err())
		}
	}
}

func protectedServerCreate(t *testing.T, conn *nats.Conn, config nats.ConsumerConfig, filtered bool) {
	t.Helper()
	subject := "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS." + config.Durable
	if filtered {
		subject += "." + config.FilterSubject
	}
	protectedServerAPI(t, conn, subject, map[string]any{"stream_name": "ENVOY_NOTIFICATIONS", "config": config})
}

func protectedServerConfig(name, filter string) nats.ConsumerConfig {
	return nats.ConsumerConfig{Durable: name, FilterSubject: filter, AckPolicy: nats.AckExplicitPolicy, AckWait: time.Hour, DeliverPolicy: nats.DeliverAllPolicy, MemoryStorage: true}
}

func protectedServerSnapshot(t *testing.T, admin *nats.Conn, name string) natsserver.ConsumerInfo {
	t.Helper()
	msg := protectedServerRequest(t, admin, "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS."+name, nil)
	var info natsserver.ConsumerInfo
	require.NoError(t, json.Unmarshal(msg.Data, &info))
	require.Equal(t, name, info.Name, "%s", msg.Data)
	return info
}

func protectedServerPull(t *testing.T, conn *nats.Conn, name string) *nats.Msg {
	t.Helper()
	msg := protectedServerRequest(t, conn, "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS."+name, map[string]any{"batch": 1})
	require.Empty(t, msg.Header.Get("Status"), "%s: %s", name, msg.Header)
	require.NotEmpty(t, msg.Reply)
	return msg
}

func protectedServerAck(t *testing.T, conn *nats.Conn, msg *nats.Msg) {
	t.Helper()
	answer, err := conn.RequestWithContext(testnats.Context(t), msg.Reply, []byte("+ACK"))
	require.NoError(t, err)
	require.Empty(t, answer.Data)
}

func TestProtectedConsumerServerListenerDaemonAndRetention(t *testing.T) {
	pc, err := natsgrant.NewProtectedConsumers([]string{"INFRA", "AB2"}, []string{"hub-a", "host.example"})
	require.NoError(t, err)
	listener, daemon := natsgrant.Listener("hub-a"), natsgrant.Daemon()
	edge, err := natsgrant.Edge("hub-a", []string{"INFRA"})
	require.NoError(t, err)
	listenerSeed, listenerPublic := testnats.User(t)
	daemonSeed, daemonPublic := testnats.User(t)
	edgeSeed, edgePublic := testnats.User(t)
	controlListenerSeed, controlListenerPublic := testnats.User(t)
	controlDaemonSeed, controlDaemonPublic := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: listenerPublic, Grant: intakeTestGrant(pc.Deny(listener, natsgrant.SessionListenerOwner("hub-a")))},
		testnats.GrantedUser{Public: daemonPublic, Grant: intakeTestGrant(pc.Deny(daemon, natsgrant.DaemonOwner()))},
		testnats.GrantedUser{Public: edgePublic, Grant: intakeTestGrant(pc.Deny(edge, natsgrant.ListenerPairOwner("hub-a")))},
		testnats.GrantedUser{Public: controlListenerPublic, Grant: intakeTestGrant(listener)},
		testnats.GrantedUser{Public: controlDaemonPublic, Grant: intakeTestGrant(daemon)},
	)
	bustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{})
	admin := testnats.Connect(t, server.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	lc, listenerErrs := intakeSeedConnection(t, server.URL(), listenerSeed)
	dc, daemonErrs := intakeSeedConnection(t, server.URL(), daemonSeed)
	ec, _ := intakeSeedConnection(t, server.URL(), edgeSeed, nats.CustomInboxPrefix(natsgrant.EdgeInboxPrefix("hub-a")))
	cl, _ := intakeSeedConnection(t, server.URL(), controlListenerSeed)
	cd, _ := intakeSeedConnection(t, server.URL(), controlDaemonSeed)
	const wake = "notifications.legion.infra.wake"
	names := []string{"legion-go-INFRA-wake-project", "legion-go-INFRA-wake-project%2", "legion-go-INFRA-dispatch", "delivery-events", "dispatch-ci", "listener-host%2Eexample"}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			config := protectedServerConfig(name, wake)
			protectedServerCreate(t, admin, config, false)
			_, err := js.Publish(wake, []byte(name), nats.Context(testnats.Context(t)))
			require.NoError(t, err)
			pending := protectedServerPull(t, admin, name)
			before, err := js.ConsumerInfo(bus.Stream, name, nats.Context(testnats.Context(t)))
			require.NoError(t, err)
			beforeState := protectedServerSnapshot(t, admin, name)
			changed := before.Config
			changed.InactiveThreshold = 24 * time.Hour
			for _, filtered := range []bool{false, true} {
				subject := "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS." + name
				if filtered {
					subject += "." + wake
				}
				protectedServerRefused(t, lc, listenerErrs, subject, map[string]any{"stream_name": bus.Stream, "config": changed})
			}
			for _, row := range []struct {
				call string
				body any
			}{
				{"PAUSE", map[string]any{"pause_until": time.Now().Add(24 * time.Hour)}},
				{"RESET", map[string]any{"seq": 1}},
				{"MSG.NEXT", map[string]any{"batch": 1, "no_wait": true}},
				{"DELETE", nil},
			} {
				protectedServerRefused(t, lc, listenerErrs, "$JS.API.CONSUMER."+row.call+".ENVOY_NOTIFICATIONS."+name, row.body)
			}
			protectedServerRefused(t, lc, listenerErrs, pending.Reply, "+ACK")
			after, err := js.ConsumerInfo(bus.Stream, name, nats.Context(testnats.Context(t)))
			require.NoError(t, err)
			require.Equal(t, before.Config, after.Config)
			require.Equal(t, before.AckFloor.Consumer, after.AckFloor.Consumer)
			require.Equal(t, before.AckFloor.Stream, after.AckFloor.Stream)
			require.Equal(t, before.Delivered.Consumer, after.Delivered.Consumer)
			require.Equal(t, before.Delivered.Stream, after.Delivered.Stream)
			require.Equal(t, before.NumAckPending, after.NumAckPending)
			afterState := protectedServerSnapshot(t, admin, name)
			require.Equal(t, beforeState.Config, afterState.Config)
			require.Equal(t, beforeState.Paused, afterState.Paused)

			require.NoError(t, js.DeleteConsumer(bus.Stream, name, nats.Context(testnats.Context(t))))
			protectedServerCreate(t, admin, config, false)
			protectedServerCreate(t, cl, changed, false)
			protectedServerCreate(t, cl, changed, true)
			updated, err := js.ConsumerInfo(bus.Stream, name, nats.Context(testnats.Context(t)))
			require.NoError(t, err)
			require.Equal(t, 24*time.Hour, updated.Config.InactiveThreshold)
			message := protectedServerPull(t, cl, name)
			protectedServerAck(t, cl, message)
			protectedServerAPI(t, cl, "$JS.API.CONSUMER.PAUSE.ENVOY_NOTIFICATIONS."+name, map[string]any{"pause_until": time.Now().Add(24 * time.Hour)})
			require.True(t, protectedServerSnapshot(t, admin, name).Paused)
			protectedServerAPI(t, cl, "$JS.API.CONSUMER.PAUSE.ENVOY_NOTIFICATIONS."+name, map[string]any{"pause_until": time.Time{}})
			reset := protectedServerAPI(t, cl, "$JS.API.CONSUMER.RESET.ENVOY_NOTIFICATIONS."+name, map[string]any{"seq": 1})
			require.Equal(t, json.RawMessage("1"), reset["reset_seq"])
			protectedServerAPI(t, cl, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS."+name, nil)
			_, err = js.ConsumerInfo(bus.Stream, name, nats.Context(testnats.Context(t)))
			require.ErrorIs(t, err, nats.ErrConsumerNotFound)
			protectedServerCreate(t, admin, config, false)
		})
	}

	t.Run("daemon ownership and refusals", func(t *testing.T) {
		own := protectedServerConfig("legion-go-INFRA-dispatch", wake)
		protectedServerCreate(t, dc, own, false)
		protectedServerAck(t, dc, protectedServerPull(t, dc, own.Durable))
		pending := protectedServerPull(t, admin, "delivery-events")
		beforeDelivery := protectedServerSnapshot(t, admin, "delivery-events")
		protectedServerRefused(t, dc, daemonErrs, "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.delivery-events", map[string]any{"batch": 1, "no_wait": true})
		protectedServerRefused(t, dc, daemonErrs, pending.Reply, "+ACK")
		afterDelivery := protectedServerSnapshot(t, admin, "delivery-events")
		require.Equal(t, beforeDelivery.Config, afterDelivery.Config)
		require.Equal(t, beforeDelivery.AckFloor.Consumer, afterDelivery.AckFloor.Consumer)
		require.Equal(t, beforeDelivery.AckFloor.Stream, afterDelivery.AckFloor.Stream)
		require.Equal(t, beforeDelivery.Delivered.Consumer, afterDelivery.Delivered.Consumer)
		require.Equal(t, beforeDelivery.Delivered.Stream, afterDelivery.Delivered.Stream)
		require.Equal(t, beforeDelivery.Paused, afterDelivery.Paused)
		protectedServerAck(t, cd, pending)
		protectedServerPull(t, cd, "delivery-events")

		retention := bus.RetentionDurableConfig()
		retention.MemoryStorage = true
		protectedServerCreate(t, admin, retention, false)
		before, err := js.ConsumerInfo(bus.Stream, retention.Durable, nats.Context(testnats.Context(t)))
		require.NoError(t, err)
		changed := retention
		changed.FilterSubjects = []string{wake}
		changed.InactiveThreshold = 24 * time.Hour
		protectedServerRefused(t, dc, daemonErrs, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS."+retention.Durable, map[string]any{"stream_name": bus.Stream, "config": changed})
		protectedServerRefused(t, dc, daemonErrs, "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS."+retention.Durable, map[string]any{"batch": 1, "no_wait": true})
		after, err := js.ConsumerInfo(bus.Stream, retention.Durable, nats.Context(testnats.Context(t)))
		require.NoError(t, err)
		require.Equal(t, before.Config, after.Config)
		protectedServerCreate(t, cd, changed, false)
		protectedServerPull(t, cd, retention.Durable)
		require.NoError(t, js.DeleteConsumer(bus.Stream, retention.Durable, nats.Context(testnats.Context(t))))
		next := retention
		next.Durable = bus.NextRetentionDurable
		protectedServerRefused(t, dc, daemonErrs, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS."+next.Durable, map[string]any{"stream_name": bus.Stream, "config": next})
		_, err = js.ConsumerInfo(bus.Stream, next.Durable, nats.Context(testnats.Context(t)))
		require.ErrorIs(t, err, nats.ErrConsumerNotFound)
		protectedServerCreate(t, cd, next, false)
		require.NoError(t, js.DeleteConsumer(bus.Stream, next.Durable, nats.Context(testnats.Context(t))))
	})

	t.Run("listener retained calls", func(t *testing.T) {
		for _, name := range []string{"listener-hub-a", "listener-hub-a%2"} {
			config := protectedServerConfig(name, wake)
			protectedServerCreate(t, lc, config, false)
			protectedServerAck(t, lc, protectedServerPull(t, lc, name))
			protectedServerRefused(t, lc, listenerErrs, "$JS.API.CONSUMER.PAUSE.ENVOY_NOTIFICATIONS."+name, map[string]any{"pause_until": time.Now().Add(24 * time.Hour)})
			protectedServerRefused(t, lc, listenerErrs, "$JS.API.CONSUMER.RESET.ENVOY_NOTIFICATIONS."+name, map[string]any{"seq": 1})
			protectedServerAPI(t, cl, "$JS.API.CONSUMER.PAUSE.ENVOY_NOTIFICATIONS."+name, map[string]any{"pause_until": time.Now().Add(24 * time.Hour)})
			protectedServerAPI(t, cl, "$JS.API.CONSUMER.PAUSE.ENVOY_NOTIFICATIONS."+name, map[string]any{"pause_until": time.Time{}})
			reset := protectedServerAPI(t, cl, "$JS.API.CONSUMER.RESET.ENVOY_NOTIFICATIONS."+name, map[string]any{"seq": 1})
			require.Equal(t, json.RawMessage("1"), reset["reset_seq"])
			protectedServerAPI(t, lc, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS."+name, nil)
			protectedServerCreate(t, ec, config, false)
			protectedServerAPI(t, ec, "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS."+name, nil)
			protectedServerAPI(t, ec, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS."+name, nil)
		}
		sessionName, ok := bus.SessionConsumerName("ses_a")
		require.True(t, ok)
		session := protectedServerConfig(sessionName, wake)
		protectedServerCreate(t, lc, session, false)
		protectedServerAck(t, lc, protectedServerPull(t, lc, session.Durable))
		protectedServerAPI(t, lc, "$JS.API.CONSUMER.PAUSE.ENVOY_NOTIFICATIONS."+session.Durable, map[string]any{"pause_until": time.Now().Add(24 * time.Hour)})
		protectedServerAPI(t, lc, "$JS.API.CONSUMER.PAUSE.ENVOY_NOTIFICATIONS."+session.Durable, map[string]any{"pause_until": time.Time{}})
		reset := protectedServerAPI(t, lc, "$JS.API.CONSUMER.RESET.ENVOY_NOTIFICATIONS."+session.Durable, map[string]any{"seq": 1})
		require.Equal(t, json.RawMessage("1"), reset["reset_seq"])
		protectedServerAPI(t, lc, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS."+session.Durable, nil)
		protectedServerCreate(t, lc, protectedServerConfig("clickhouse-notifications", wake), false)
		for _, name := range []string{bus.RetentionDurable, bus.NextRetentionDurable, "keep-to-max-age-g5"} {
			retention := bus.RetentionDurableConfig()
			retention.Durable = name
			retention.MemoryStorage = true
			protectedServerCreate(t, lc, retention, false)
		}
		older := bus.RetentionDurableConfig()
		older.Durable = "keep-to-max-age-g6"
		protectedServerCreate(t, admin, older, false)
		protectedServerAPI(t, lc, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.keep-to-max-age-g6", nil)
	})
}

// publishAnswer is the stream's answer to a publish, or nil where the server refuses it. It returns at
// whichever comes first, so a grant that is wrong either way fails its test at once.
func publishAnswer(t *testing.T, conn *nats.Conn, errs <-chan error, subject, value string) *nats.Msg {
	t.Helper()
	answers := make(chan *nats.Msg, 1)
	inbox, err := conn.ChanSubscribe(conn.NewInbox(), answers)
	require.NoError(t, err)
	defer func() { require.NoError(t, inbox.Unsubscribe()) }()
	require.NoError(t, conn.PublishRequest(subject, inbox.Subject, []byte(value)))
	give := testnats.Context(t)
	for {
		select {
		case answer := <-answers:
			return answer
		case err := <-errs:
			if errors.Is(err, nats.ErrPermissionViolation) && strings.Contains(err.Error(), `Publish to "`+subject+`"`) {
				return nil
			}
			if errors.Is(err, nats.ErrPermissionViolation) && strings.Contains(err.Error(), "Subscription to") {
				t.Fatalf("%s cannot hear its answers: %v", value, err)
			}
		case <-give.Done():
			t.Fatalf("%s publishes %s with no refusal and no answer: %v", value, subject, context.Cause(give))
		}
	}
}

func TestHostWakeLaneServerRefusesTheHostUser(t *testing.T) {
	grant := natsgrant.Host("host-a")
	control := grant
	control.PublishDeny = slices.DeleteFunc(slices.Clone(grant.PublishDeny), func(subject string) bool {
		return subject == "notifications.legion.*.wake" || subject == "private.*.notifications.legion.*.wake"
	})
	seed, public := testnats.User(t)
	controlSeed, controlPublic := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: public, Grant: intakeTestGrant(grant)},
		testnats.GrantedUser{Public: controlPublic, Grant: intakeTestGrant(control)},
	)
	bustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{})
	admin := testnats.Connect(t, server.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	host, errs := intakeSeedConnection(t, server.URL(), seed)
	unprotected, _ := intakeSeedConnection(t, server.URL(), controlSeed)
	for _, subject := range []string{"notifications.legion.infra.wake", "private.INFRA.notifications.legion.infra.wake"} {
		require.Nil(t, publishAnswer(t, host, errs, subject, "Host"), "Host publishes %s", subject)
		_, err := js.GetLastMsg(bus.Stream, subject, nats.Context(testnats.Context(t)))
		require.ErrorIs(t, err, nats.ErrMsgNotFound)
	}
	hostJS, err := host.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = hostJS.Publish("notifications.legion.wake", []byte("listener_ready"), nats.Context(testnats.Context(t)))
	require.NoError(t, err)
	stored, err := js.GetLastMsg(bus.Stream, "notifications.legion.wake", nats.Context(testnats.Context(t)))
	require.NoError(t, err)
	require.Equal(t, "listener_ready", string(stored.Data))
	controlJS, err := unprotected.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = controlJS.Publish("notifications.legion.infra.wake", []byte("control"), nats.Context(testnats.Context(t)))
	require.NoError(t, err)
	stored, err = js.GetLastMsg(bus.Stream, "notifications.legion.infra.wake", nats.Context(testnats.Context(t)))
	require.NoError(t, err)
	require.Equal(t, "control", string(stored.Data))
}

func TestPrivateWakeServerRefusesEachListenerWriterAndTakesItsSharedAndProjectWakes(t *testing.T) {
	project := contracts.LegionWakeSubject("acme")
	private := "private.ACME." + project
	familyAt := slices.IndexFunc(natsgrant.ProtectedFamilies(), func(f natsgrant.ProtectedFamily) bool {
		return f.Capture == bus.PrivateLegionWakeSubjects()
	})
	require.GreaterOrEqual(t, familyAt, 0, "no protected family captures %s", bus.PrivateLegionWakeSubjects())
	family := natsgrant.ProtectedFamilies()[familyAt]
	var writers []natsgrant.Builder
	for _, builder := range natsgrant.Builders() {
		if slices.Contains(family.Writers, builder.Name) {
			writers = append(writers, builder)
		}
	}
	listenerAt := slices.IndexFunc(writers, func(b natsgrant.Builder) bool { return b.Name == "Listener" })
	require.GreaterOrEqual(t, listenerAt, 0, "the private wake family's writers hold no Listener grant: %v", family.Writers)
	control := writers[listenerAt].Grant
	control.Publish = append(slices.Clone(control.Publish), private)
	type user struct {
		name  string
		grant natsgrant.Permissions
		seed  string
	}
	users := []user{{name: "control", grant: control}}
	for _, w := range writers {
		users = append(users, user{name: w.Name, grant: w.Grant})
	}
	var granted []testnats.GrantedUser
	for i := range users {
		seed, public := testnats.User(t)
		users[i].seed = seed
		granted = append(granted, testnats.GrantedUser{Public: public, Grant: intakeTestGrant(users[i].grant)})
	}
	server := testnats.StartGranted(t, granted...)
	bustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{})
	admin := testnats.Connect(t, server.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	stored := func(t *testing.T, subject, value string) {
		t.Helper()
		last, err := js.GetLastMsg(bus.Stream, subject, nats.Context(testnats.Context(t)))
		require.NoError(t, err)
		require.Equal(t, value, string(last.Data))
	}
	t.Run("control", func(t *testing.T) {
		conn, errs := intakeSeedConnection(t, server.URL(), users[0].seed)
		require.NotNil(t, publishAnswer(t, conn, errs, private, "control"), "a grant that admits %s is refused it", private)
		stored(t, private, "control")
	})
	for _, u := range users[1:] {
		t.Run(u.name, func(t *testing.T) {
			conn, errs := intakeSeedConnection(t, server.URL(), u.seed)
			require.Nil(t, publishAnswer(t, conn, errs, private, u.name), "%s publishes %s", u.name, private)
			stored(t, private, "control")
			for _, subject := range []string{bus.LegionWakeTopic, project} {
				require.NotNil(t, publishAnswer(t, conn, errs, subject, u.name), "%s is refused %s", u.name, subject)
				stored(t, subject, u.name)
			}
		})
	}
}
