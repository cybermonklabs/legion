//go:build unix

package natsgrant_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	nats "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

const sessionWatchOn = bus.Stream + "." + natsgrant.SessionWatchDurable

func sessionWatchConsumerConfig() jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:       natsgrant.SessionWatchDurable,
		FilterSubject: bus.LegionWakeTopic,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       time.Hour,
		DeliverPolicy: jetstream.DeliverAllPolicy,
		MemoryStorage: true,
	}
}

func sessionWatchCreateBody(config nats.ConsumerConfig) map[string]any {
	return map[string]any{"stream_name": bus.Stream, "config": config}
}

func requireSessionWatchDurableKept(t *testing.T, admin *nats.Conn, before natsserver.ConsumerInfo) {
	t.Helper()
	info := protectedServerSnapshot(t, admin, natsgrant.SessionWatchDurable)
	require.Equal(t, bus.LegionWakeTopic, info.Config.FilterSubject)
	require.Equal(t, before.Config, info.Config)
	require.Equal(t, before.AckFloor, info.AckFloor)
	require.Equal(t, before.Delivered, info.Delivered)
	require.False(t, info.Paused)
}

func TestSessionWatchServerCreatesAndReadsItsDurableAndNothingElse(t *testing.T) {
	pc, err := natsgrant.NewProtectedConsumers([]string{"INFRA"}, []string{"hub-a"})
	require.NoError(t, err)
	grant := pc.Deny(natsgrant.SessionWatch(), natsgrant.SessionWatchOwner())
	require.Equal(t, natsgrant.SessionWatch().Publish, grant.Publish)
	require.Equal(t, natsgrant.SessionWatch().Subscribe, grant.Subscribe)
	require.Empty(t, grant.PublishDeny, "the protected list takes none of the watch's calls away from it")
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: intakeTestGrant(grant)})
	bustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{})
	admin := testnats.Connect(t, server.AdminURL)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	require.NoError(t, bustest.ProvisionPrivateProjects(adminJS, 1))
	adminKV, err := adminJS.KeyValue(bus.PrivateProjectsBucket)
	require.NoError(t, err)
	_, err = adminKV.Put("PRIV", []byte("private"))
	require.NoError(t, err)
	_, err = adminJS.Publish("notifications.legion.infra.wake", []byte("a project's wake"), nats.Context(testnats.Context(t)))
	require.NoError(t, err)
	stored, err := adminJS.Publish(bus.LegionWakeTopic, []byte("wake"), nats.Context(testnats.Context(t)))
	require.NoError(t, err)

	conn, errs := intakeSeedConnection(t, server.URL(), seed, nats.CustomInboxPrefix(natsgrant.SessionWatchInbox))
	ctx := testnats.Context(t)
	js, err := jetstream.New(conn)
	require.NoError(t, err)
	consumer, err := js.CreateOrUpdateConsumer(ctx, bus.Stream, sessionWatchConsumerConfig())
	require.NoError(t, err, "the watch creates its durable")
	batch, err := consumer.Fetch(1, jetstream.FetchContext(ctx))
	require.NoError(t, err)
	var read []jetstream.Msg
	for msg := range batch.Messages() {
		read = append(read, msg)
	}
	require.NoError(t, batch.Error())
	require.Len(t, read, 1, "the durable delivers the shared wake and not the project's")
	require.Equal(t, "wake", string(read[0].Data()))
	require.Equal(t, bus.LegionWakeTopic, read[0].Subject())
	require.NoError(t, read[0].DoubleAck(ctx), "the watch acknowledges its wake")
	info, err := consumer.Info(ctx)
	require.NoError(t, err, "the watch reads its durable's info")
	require.Equal(t, bus.LegionWakeTopic, info.Config.FilterSubject)
	require.Zero(t, info.NumAckPending)
	require.Equal(t, stored.Sequence, info.AckFloor.Stream)
	again, err := js.CreateOrUpdateConsumer(ctx, bus.Stream, sessionWatchConsumerConfig())
	require.NoError(t, err, "the watch creates its durable again over itself, as at each restart")
	kept, err := again.Info(ctx)
	require.NoError(t, err)
	require.Equal(t, info.Config, kept.Config, "the create again changed the durable")
	require.Equal(t, info.AckFloor, kept.AckFloor, "the create again lost the durable's place")
	require.Zero(t, kept.NumPending, "the create again delivers a wake it already acknowledged")

	t.Run("the private projects bucket", func(t *testing.T) {
		key := "$KV." + bus.PrivateProjectsBucket + ".PRIV"
		info := protectedServerAPI(t, conn, "$JS.API.STREAM.INFO.KV_"+bus.PrivateProjectsBucket, map[string]any{"subjects_filter": "$KV." + bus.PrivateProjectsBucket + ".>"})
		var listing struct {
			Subjects map[string]uint64 `json:"subjects"`
		}
		require.NoError(t, json.Unmarshal(info["state"], &listing))
		require.Equal(t, map[string]uint64{key: 1}, listing.Subjects, "the watch lists the bucket's keys by its stream info")
		answer := protectedServerAPI(t, conn, "$JS.API.STREAM.MSG.GET.KV_"+bus.PrivateProjectsBucket, map[string]any{"last_by_subj": key})
		var last struct {
			Subject string `json:"subject"`
			Data    []byte `json:"data"`
		}
		require.NoError(t, json.Unmarshal(answer["message"], &last))
		require.Equal(t, key, last.Subject)
		require.Equal(t, "private", string(last.Data), "the watch reads a key's last record by a stream message get")

		stream, err := js.Stream(ctx, "KV_"+bus.PrivateProjectsBucket)
		require.NoError(t, err, "a plain nats.go client reads the bucket's stream info")
		require.True(t, stream.CachedInfo().Config.AllowDirect, "the bucket answers direct gets, which nats.go's own key read sends")
		protectedServerRefused(t, conn, errs, "$JS.API.DIRECT.GET.KV_"+bus.PrivateProjectsBucket+"."+key, nil)
		bucket, err := js.KeyValue(ctx, bus.PrivateProjectsBucket)
		require.NoError(t, err, "a plain nats.go client opens the bucket")
		listCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		_, err = bucket.ListKeys(listCtx)
		require.Error(t, err, "nats.go's listing, through an ordered consumer, was answered")
		refusal := "Publish to \"$JS.API.CONSUMER.CREATE.KV_" + bus.PrivateProjectsBucket + "."
		select {
		case err := <-errs:
			require.ErrorContains(t, err, refusal)
		case <-testnats.Context(t).Done():
			t.Fatal("no refusal of nats.go's listing")
		}
		for drained := false; !drained; {
			select {
			case err := <-errs:
				require.ErrorContains(t, err, refusal)
			case <-time.After(500 * time.Millisecond):
				drained = true
			}
		}
	})

	t.Run("no consumer of the private projects bucket", func(t *testing.T) {
		const stream = "KV_" + bus.PrivateProjectsBucket
		other, err := adminJS.AddConsumer(stream, &nats.ConsumerConfig{
			Durable: "listener-hub-a-private", FilterSubject: "$KV." + bus.PrivateProjectsBucket + ".>",
			AckPolicy: nats.AckExplicitPolicy, MemoryStorage: true,
		}, nats.Context(testnats.Context(t)))
		require.NoError(t, err)
		protectedServerRefused(t, conn, errs, "$JS.API.CONSUMER.DELETE."+stream+"."+other.Name, nil)
		_, err = adminJS.ConsumerInfo(stream, other.Name, nats.Context(testnats.Context(t)))
		require.NoError(t, err, "the watch deleted another client's consumer of the bucket")
		push := nats.ConsumerConfig{
			Name: "w1", FilterSubject: "$KV." + bus.PrivateProjectsBucket + ".>", DeliverSubject: "_INBOX.cistate.daemon",
			AckPolicy: nats.AckNonePolicy, MemoryStorage: true,
		}
		body := map[string]any{"stream_name": stream, "config": push}
		protectedServerRefused(t, conn, errs, "$JS.API.CONSUMER.CREATE."+stream+".w1.$KV."+bus.PrivateProjectsBucket+".>", body)
		protectedServerRefused(t, conn, errs, "$JS.API.CONSUMER.CREATE."+stream+".w1", body)
		protectedServerRefused(t, conn, errs, "$JS.API.CONSUMER.CREATE."+stream, body)
		_, err = adminJS.ConsumerInfo(stream, "w1", nats.Context(testnats.Context(t)))
		require.ErrorIs(t, err, nats.ErrConsumerNotFound, "the watch made a push consumer of the bucket")
		require.Nil(t, publishAnswer(t, conn, errs, "$JS.FC."+stream+".w1.x", ""), "the watch sent the bucket a flow-control reply")
	})

	t.Run("refusals", func(t *testing.T) {
		before := protectedServerSnapshot(t, admin, natsgrant.SessionWatchDurable)
		changed := protectedServerConfig(natsgrant.SessionWatchDurable, bus.LegionWakeTopic)
		changed.InactiveThreshold = 24 * time.Hour
		for _, name := range []string{"legion-go-INFRA-wake", "listener-hub-a", natsgrant.SessionWatchDurable + "-2"} {
			other := protectedServerConfig(name, bus.LegionWakeTopic)
			protectedServerRefused(t, conn, errs, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+name+"."+bus.LegionWakeTopic, sessionWatchCreateBody(other))
			_, err := adminJS.ConsumerInfo(bus.Stream, name, nats.Context(testnats.Context(t)))
			require.ErrorIs(t, err, nats.ErrConsumerNotFound, "%s", name)
		}
		for _, filter := range []string{"notifications.legion.infra.wake", "notifications.envoy.deliver.ses_a"} {
			other := changed
			other.FilterSubject = filter
			protectedServerRefused(t, conn, errs, "$JS.API.CONSUMER.CREATE."+sessionWatchOn+"."+filter, sessionWatchCreateBody(other))
		}
		wide := changed
		wide.FilterSubject = "notifications.>"
		protectedServerRefused(t, conn, errs, "$JS.API.CONSUMER.CREATE."+sessionWatchOn, sessionWatchCreateBody(wide))
		protectedServerRefused(t, conn, errs, "$JS.API.CONSUMER.DURABLE.CREATE."+sessionWatchOn, sessionWatchCreateBody(wide))
		for _, config := range []nats.ConsumerConfig{wide, {Durable: natsgrant.SessionWatchDurable, FilterSubjects: []string{bus.LegionWakeTopic, "notifications.legion.infra.wake"}, AckPolicy: nats.AckExplicitPolicy, MemoryStorage: true}} {
			answer := protectedServerRequest(t, conn, "$JS.API.CONSUMER.CREATE."+sessionWatchOn+"."+bus.LegionWakeTopic, sessionWatchCreateBody(config))
			var reply map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(answer.Data, &reply))
			require.NotEmpty(t, reply["error"], "nats-server took a create whose body widens the filter of its subject: %s", answer.Data)
		}
		for _, row := range []struct {
			call string
			body any
		}{
			{"DELETE", nil},
			{"PAUSE", map[string]any{"pause_until": time.Now().Add(24 * time.Hour)}},
			{"RESET", map[string]any{"seq": 1}},
		} {
			protectedServerRefused(t, conn, errs, "$JS.API.CONSUMER."+row.call+"."+sessionWatchOn, row.body)
		}
		requireSessionWatchDurableKept(t, admin, before)
		for _, subject := range []string{
			"$JS.API.STREAM.INFO." + bus.Stream,
			"$JS.API.CONSUMER.INFO." + bus.Stream + ".legion-go-INFRA-wake",
			"$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + ".legion-go-INFRA-wake",
			"$JS.API.STREAM.PURGE.KV_" + bus.PrivateProjectsBucket,
			"$JS.API.STREAM.MSG.DELETE.KV_" + bus.PrivateProjectsBucket,
			"$JS.API.DIRECT.GET.KV_" + bus.PrivateProjectsBucket + ".$KV." + bus.PrivateProjectsBucket + ".PRIV",
		} {
			protectedServerRefused(t, conn, errs, subject, nil)
		}
		for _, subject := range []string{bus.LegionWakeTopic, "notifications.legion.infra.wake"} {
			before, err := adminJS.GetLastMsg(bus.Stream, subject, nats.Context(testnats.Context(t)))
			require.NoError(t, err)
			require.Nil(t, publishAnswer(t, conn, errs, subject, "watch"), "the watch publishes %s", subject)
			after, err := adminJS.GetLastMsg(bus.Stream, subject, nats.Context(testnats.Context(t)))
			require.NoError(t, err)
			require.Equal(t, before.Sequence, after.Sequence, "%s", subject)
		}
		write := "$KV." + bus.PrivateProjectsBucket + ".PRIV"
		require.Nil(t, publishAnswer(t, conn, errs, write, "public"), "the watch writes the private projects bucket")
		kept, err := adminKV.Get("PRIV")
		require.NoError(t, err)
		require.Equal(t, "private", string(kept.Value()))
	})
}

func sessionWatchTakeovers(t *testing.T, conn *nats.Conn, errs <-chan error, pending *nats.Msg, changed nats.ConsumerConfig) {
	t.Helper()
	for _, subject := range []string{
		"$JS.API.CONSUMER.CREATE." + sessionWatchOn,
		"$JS.API.CONSUMER.CREATE." + sessionWatchOn + "." + bus.LegionWakeTopic,
		"$JS.API.CONSUMER.DURABLE.CREATE." + sessionWatchOn,
	} {
		protectedServerRefused(t, conn, errs, subject, sessionWatchCreateBody(changed))
	}
	for _, row := range []struct {
		call string
		body any
	}{
		{"DELETE", nil},
		{"PAUSE", map[string]any{"pause_until": time.Now().Add(24 * time.Hour)}},
		{"RESET", map[string]any{"seq": 1}},
		{"MSG.NEXT", map[string]any{"batch": 1, "no_wait": true}},
	} {
		protectedServerRefused(t, conn, errs, "$JS.API.CONSUMER."+row.call+"."+sessionWatchOn, row.body)
	}
	protectedServerRefused(t, conn, errs, pending.Reply, "+ACK")
}

// The edge listener and the daemon are refused the session watch's durable: its create, by each of
// its create subjects, its delete, pause, reset and pull, and the acknowledgement of its pending
// wake, and the durable stays as it was. The listener's row is TestProtectedConsumerServerListenerDaemonAndRetention's.
// The control: the edge's and the daemon's grants without the protected list take the durable.
func TestProtectedSessionWatchDurableServerRefusesTheEdgeAndTheDaemon(t *testing.T) {
	pc, err := natsgrant.NewProtectedConsumers([]string{"INFRA", "AB2"}, []string{"hub-a"})
	require.NoError(t, err)
	daemon := natsgrant.Daemon()
	edge, err := natsgrant.Edge("hub-a", []string{"INFRA"})
	require.NoError(t, err)
	watchSeed, watchPublic := testnats.User(t)
	edgeSeed, edgePublic := testnats.User(t)
	daemonSeed, daemonPublic := testnats.User(t)
	rawEdgeSeed, rawEdgePublic := testnats.User(t)
	rawDaemonSeed, rawDaemonPublic := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: watchPublic, Grant: intakeTestGrant(pc.Deny(natsgrant.SessionWatch(), natsgrant.SessionWatchOwner()))},
		testnats.GrantedUser{Public: edgePublic, Grant: intakeTestGrant(pc.Deny(edge, natsgrant.ListenerPairOwner("hub-a")))},
		testnats.GrantedUser{Public: daemonPublic, Grant: intakeTestGrant(pc.Deny(daemon, natsgrant.DaemonOwner()))},
		testnats.GrantedUser{Public: rawEdgePublic, Grant: intakeTestGrant(edge)},
		testnats.GrantedUser{Public: rawDaemonPublic, Grant: intakeTestGrant(daemon)},
	)
	bustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{})
	admin := testnats.Connect(t, server.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	wc, _ := intakeSeedConnection(t, server.URL(), watchSeed, nats.CustomInboxPrefix(natsgrant.SessionWatchInbox))
	ec, edgeErrs := intakeSeedConnection(t, server.URL(), edgeSeed, nats.CustomInboxPrefix(natsgrant.EdgeInboxPrefix("hub-a")))
	dc, daemonErrs := intakeSeedConnection(t, server.URL(), daemonSeed)
	re, _ := intakeSeedConnection(t, server.URL(), rawEdgeSeed, nats.CustomInboxPrefix(natsgrant.EdgeInboxPrefix("hub-a")))
	rd, rawDaemonErrs := intakeSeedConnection(t, server.URL(), rawDaemonSeed)
	for _, subject := range []string{bus.LegionWakeTopic, "notifications.legion.infra.wake"} {
		_, err := js.Publish(subject, []byte(subject), nats.Context(testnats.Context(t)))
		require.NoError(t, err)
	}
	config := protectedServerConfig(natsgrant.SessionWatchDurable, bus.LegionWakeTopic)
	protectedServerCreate(t, wc, config, true)
	pending := protectedServerPull(t, wc, natsgrant.SessionWatchDurable)
	changed := config
	changed.InactiveThreshold = 24 * time.Hour

	for _, row := range []struct {
		who  string
		conn *nats.Conn
		errs <-chan error
	}{
		{"edge", ec, edgeErrs},
		{"daemon", dc, daemonErrs},
	} {
		t.Run(row.who+" is refused the watch's durable", func(t *testing.T) {
			before, err := js.ConsumerInfo(bus.Stream, natsgrant.SessionWatchDurable, nats.Context(testnats.Context(t)))
			require.NoError(t, err)
			sessionWatchTakeovers(t, row.conn, row.errs, pending, changed)
			after, err := js.ConsumerInfo(bus.Stream, natsgrant.SessionWatchDurable, nats.Context(testnats.Context(t)))
			require.NoError(t, err)
			require.Equal(t, before.Config, after.Config)
			require.Equal(t, before.AckFloor.Stream, after.AckFloor.Stream)
			require.Equal(t, before.Delivered.Stream, after.Delivered.Stream)
			require.Equal(t, before.NumAckPending, after.NumAckPending)
			require.False(t, protectedServerSnapshot(t, admin, natsgrant.SessionWatchDurable).Paused)
		})
	}
	protectedServerAck(t, wc, pending)

	t.Run("control: the grants without the protected list take the durable", func(t *testing.T) {
		protectedServerCreate(t, re, changed, true)
		protectedServerAPI(t, re, "$JS.API.CONSUMER.PAUSE."+sessionWatchOn, map[string]any{"pause_until": time.Now().Add(24 * time.Hour)})
		require.True(t, protectedServerSnapshot(t, admin, natsgrant.SessionWatchDurable).Paused)
		protectedServerAPI(t, re, "$JS.API.CONSUMER.DELETE."+sessionWatchOn, nil)
		_, err = js.ConsumerInfo(bus.Stream, natsgrant.SessionWatchDurable, nats.Context(testnats.Context(t)))
		require.ErrorIs(t, err, nats.ErrConsumerNotFound)

		protectedServerCreate(t, wc, config, true)
		protectedServerCreate(t, rd, changed, true)
		require.Equal(t, 24*time.Hour, protectedServerSnapshot(t, admin, natsgrant.SessionWatchDurable).Config.InactiveThreshold)
		_, err = js.Publish(bus.LegionWakeTopic, []byte("a wake after the watch's acknowledgement"), nats.Context(testnats.Context(t)))
		require.NoError(t, err)
		protectedServerAck(t, rd, protectedServerPull(t, rd, natsgrant.SessionWatchDurable))
		protectedServerRefused(t, rd, rawDaemonErrs, "$JS.API.CONSUMER.DELETE."+sessionWatchOn, nil)
	})
}

func sessionWatchBucket(t *testing.T, ctx context.Context, url, seed string) (bus.KeyValue, *nats.Conn, <-chan error) {
	t.Helper()
	conn, errs := intakeSeedConnection(t, url, seed, nats.CustomInboxPrefix(natsgrant.SessionWatchInbox))
	js, err := bus.JetStreamOn(conn)
	require.NoError(t, err)
	kv, err := bus.OpenKeyValue(ctx, conn, js, bus.PrivateProjectsBucket)
	require.NoError(t, err, "the watch opens the bucket")
	return kv, conn, errs
}

func sessionWatchLookups(t *testing.T, url, seed string) (map[string]string, <-chan error, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(testnats.Context(t), 3*time.Second)
	defer cancel()
	kv, conn, errs := sessionWatchBucket(t, ctx, url, seed)
	state, err := kv.ReadStreamState(ctx)
	if err != nil {
		return nil, errs, err
	}
	listed, err := kv.StoredKeys(ctx, ">", state.LastSeq)
	if err != nil {
		return nil, errs, err
	}
	read := map[string]string{}
	for _, key := range listed {
		entry, err := kv.GetListedFromLeader(ctx, key)
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return read, errs, err
		}
		read[key] = string(entry.Value())
	}
	require.NoError(t, conn.Flush())
	return read, errs, nil
}

func observeJetStreamAPI(t *testing.T, admin *nats.Conn) func() []string {
	t.Helper()
	sub, err := admin.SubscribeSync("$JS.API.>")
	require.NoError(t, err)
	require.NoError(t, admin.Flush())
	return func() []string {
		require.NoError(t, admin.Flush())
		seen := map[string]bool{}
		for {
			msg, err := sub.NextMsg(200 * time.Millisecond)
			if err != nil {
				require.ErrorIs(t, err, nats.ErrTimeout)
				require.NoError(t, sub.Unsubscribe())
				return slices.Sorted(maps.Keys(seen))
			}
			seen[msg.Subject] = true
		}
	}
}

// theorem-session's watch reads the private projects bucket by lookups alone: the stream's state,
// the keys its stream info lists through that sequence, and each key from the stream's leader by
// bus.KeyValue.GetListedFromLeader. That read passes over a key only where its newest record is a
// deletion or the stream no longer lists it. A key that the stream still lists and the leader
// cannot read, an answer with error code 10037 among them, fails the read, so the list is unknown:
// the rule of cmd/cipherd/README.md. An admin connection records each JetStream API request of the
// account that reaches the server's routing. A request the server refuses is never routed, so a
// refusal shows only in the refused client's errors.
func TestSessionWatchReadsThePrivateProjectsBucketByLookupsAlone(t *testing.T) {
	const lookups = "$JS.API.STREAM.INFO.KV_" + bus.PrivateProjectsBucket
	const messageGet = "$JS.API.STREAM.MSG.GET.KV_" + bus.PrivateProjectsBucket
	dispatchSeed, dispatchKey := testnats.User(t)
	dispatchGrant := natsgrant.Dispatch("hub-a", storeWords)
	dispatchGrant.Publish = append(dispatchGrant.Publish, natsgrant.PrivateProjectsWrite()...)
	watchSeed, watchKey := testnats.User(t)
	unreadSeed, unreadKey := testnats.User(t)
	unread := natsgrant.SessionWatch()
	unread.Publish = slices.DeleteFunc(slices.Clone(unread.Publish), func(subject string) bool { return subject == messageGet })
	require.Len(t, unread.Publish, len(natsgrant.SessionWatch().Publish)-1, "the control grant still holds the message get")
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: dispatchKey, Grant: streamNamesServerGrant(dispatchGrant)},
		testnats.GrantedUser{Public: watchKey, Grant: intakeTestGrant(natsgrant.SessionWatch())},
		testnats.GrantedUser{Public: unreadKey, Grant: intakeTestGrant(unread)},
	)
	admin := testnats.Connect(t, server.AdminURL)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	require.NoError(t, bustest.ProvisionPrivateProjects(adminJS, 1))
	writer, err := bus.ConnectPrivateProjects([]string{server.URL()}, bus.WithEnvironment(testnats.SeedOnly(dispatchSeed)))
	require.NoError(t, err)
	synced, err := writer.Sync(testnats.Context(t), func(context.Context, map[string]int64) (map[string]bus.ProjectPrivacy, error) {
		return map[string]bus.ProjectPrivacy{"PRIV": {Explained: true, Newest: 1, NewestState: "committed"}}, nil
	})
	require.NoError(t, err)
	require.Equal(t, []string{"PRIV"}, synced.Put)
	writer.Close()

	observed := observeJetStreamAPI(t, admin)
	read, errs, err := sessionWatchLookups(t, server.URL(), watchSeed)
	require.NoError(t, err, "the watch reads the bucket by lookups")
	require.Contains(t, read, bus.PrivateProjectsSyncedKey)
	delete(read, bus.PrivateProjectsSyncedKey)
	require.Equal(t, map[string]string{"PRIV": "1 committed"}, read)
	require.Equal(t, []string{lookups, messageGet}, observed(), "the watch's reads reach the bucket by more than its stream info and message get")
	select {
	case err := <-errs:
		t.Fatalf("the server refused a call of the watch's reader: %v", err)
	default:
	}
	info, err := adminJS.StreamInfo("KV_"+bus.PrivateProjectsBucket, nats.Context(testnats.Context(t)))
	require.NoError(t, err)
	require.Zero(t, info.State.Consumers, "the watch's reads made a consumer of the bucket")

	t.Run("control: without the message get the listing fails", func(t *testing.T) {
		observed := observeJetStreamAPI(t, admin)
		_, errs, err := sessionWatchLookups(t, server.URL(), unreadSeed)
		require.Error(t, err, "the watch's reader listed the bucket without the message get")
		select {
		case err := <-errs:
			require.ErrorContains(t, err, "Publish to \""+messageGet+"\"")
		case <-testnats.Context(t).Done():
			t.Fatal("no refusal of the message get")
		}
		require.Equal(t, []string{lookups}, observed(), "the observer saw a refused call, so it cannot tell a refusal from a read")
	})
}

// The deployed hub is a cluster, so the watch's calls run here on three servers too: the
// durable's create, its create again over itself, a pull and its acknowledgement on a stream with
// three replicas, and the bucket's lookups on a bucket with three. A pull finds no responder until the
// server that it reaches knows the new durable's leader, so the test waits, as the admin, for the
// durable's 3 copies, and then pulls again after such an answer.
func TestSessionWatchOnAClusteredHub(t *testing.T) {
	adminSeed, adminKey := testnats.User(t)
	watchSeed, watchKey := testnats.User(t)
	config := fmt.Sprintf("authorization {\n  users = [\n    { nkey: %q }\n    { nkey: %q, permissions: %s }\n  ]\n}\n",
		adminKey, watchKey, intakeTestGrant(natsgrant.SessionWatch()).Config())
	cluster := testnats.StartClusterConfigWithSeed(t, 3, config, adminSeed)
	bustest.ProvisionStream(t, cluster.URLs(), testnatsstream.Settings{Replicas: 3, Environment: testnats.SeedOnly(adminSeed)})
	admin, _ := intakeSeedConnection(t, cluster.URL(), adminSeed)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	require.NoError(t, bustest.ProvisionPrivateProjects(adminJS, 3))
	adminKV, err := adminJS.KeyValue(bus.PrivateProjectsBucket)
	require.NoError(t, err)
	written := map[string]string{"PRIV": "1 committed", bus.PrivateProjectsSyncedKey: time.Now().UTC().Format(time.RFC3339Nano)}
	for key, value := range written {
		_, err = adminKV.Put(key, []byte(value))
		require.NoError(t, err)
	}
	stored, err := adminJS.Publish(bus.LegionWakeTopic, []byte("wake"), nats.Context(testnats.Context(t)))
	require.NoError(t, err)

	conn, errs := intakeSeedConnection(t, cluster.URL(), watchSeed, nats.CustomInboxPrefix(natsgrant.SessionWatchInbox))
	ctx := testnats.Context(t)
	js, err := jetstream.New(conn)
	require.NoError(t, err)
	consumer, err := js.CreateOrUpdateConsumer(ctx, bus.Stream, sessionWatchConsumerConfig())
	require.NoError(t, err, "the watch creates its durable on the cluster")
	testnats.AwaitConsumerCopies(t, adminJS, bus.Stream, natsgrant.SessionWatchDurable, 3)
	var read []jetstream.Msg
	require.NoError(t, testwait.Until(t, "a pull that finds the durable's leader", func() (error, bool) {
		batch, err := consumer.Fetch(1, jetstream.FetchContext(ctx))
		if err != nil {
			return err, true
		}
		for msg := range batch.Messages() {
			read = append(read, msg)
		}
		return batch.Error(), !errors.Is(batch.Error(), nats.ErrNoResponders)
	}))
	require.Len(t, read, 1)
	require.Equal(t, bus.LegionWakeTopic, read[0].Subject())
	require.NoError(t, read[0].DoubleAck(ctx))
	_, err = js.CreateOrUpdateConsumer(ctx, bus.Stream, sessionWatchConsumerConfig())
	require.NoError(t, err, "the watch creates its durable again over itself on the cluster")
	info, err := consumer.Info(ctx)
	require.NoError(t, err)
	require.Equal(t, stored.Sequence, info.AckFloor.Stream, "the create again lost the durable's place")
	require.Len(t, info.Cluster.Replicas, 2, "the durable is not replicated across the cluster")

	lookups, lookupErrs, err := sessionWatchLookups(t, cluster.URL(), watchSeed)
	require.NoError(t, err, "the watch reads the bucket by lookups on the cluster")
	require.Equal(t, written, lookups)
	for _, refusals := range []<-chan error{errs, lookupErrs} {
		select {
		case err := <-refusals:
			t.Fatalf("the cluster refused a call of the watch: %v", err)
		default:
		}
	}
}
