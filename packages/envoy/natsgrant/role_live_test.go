//go:build unix

package natsgrant_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestRoleGrantsSeparateActualRPCStorageAndSubscriptions(t *testing.T) {
	rpcSeed, rpcKey := testnats.User(t)
	storeSeed, storeKey := testnats.User(t)
	hub := testnats.StartGranted(t,
		testnats.GrantedUser{Public: rpcKey, Grant: streamNamesServerGrant(natsgrant.RoleRPC())},
		testnats.GrantedUser{Public: storeKey, Grant: streamNamesServerGrant(natsgrant.RoleStorage())},
	)
	admin := testnats.Connect(t, hub.AdminURL)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = adminJS.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: "envoy_role_leases", Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	rpc, rpcErrors := streamNamesConnection(t, hub.URL(), rpcSeed, "role-rpc", natsgo.CustomInboxPrefix(natsgrant.RoleRPCInbox))
	storage, storageErrors := streamNamesConnection(t, hub.URL(), storeSeed, "role-storage", natsgo.CustomInboxPrefix(natsgrant.RoleStorageInbox))
	service, err := micro.AddService(rpc, micro.Config{Name: native.RoleServiceName, Version: "1.0.0"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, service.Stop()) })
	const read = "envoy.roles.v1.read.dispatch.dispatch-a"
	require.NoError(t, service.AddEndpoint("read", micro.HandlerFunc(func(request micro.Request) {
		require.NoError(t, request.Respond([]byte("read-answer")))
	}), micro.WithEndpointSubject(read)))
	require.NoError(t, rpc.FlushWithContext(testnats.Context(t)))
	caller, err := natsgo.Connect(hub.AdminURL, natsgo.CustomInboxPrefix("_INBOX_envoy.dispatch.dispatch-a"))
	require.NoError(t, err)
	t.Cleanup(caller.Close)
	answer, err := caller.RequestWithContext(testnats.Context(t), read, nil)
	require.NoError(t, err)
	require.Equal(t, "read-answer", string(answer.Data))
	for _, subject := range []string{"$SRV.PING.envoy-roles", "$SRV.INFO.envoy-roles", "$SRV.STATS.envoy-roles"} {
		answer, err := caller.RequestWithContext(testnats.Context(t), subject, nil)
		require.NoError(t, err, subject)
		require.NotEmpty(t, answer.Data)
	}
	storeJS, err := storage.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = storeJS.Publish("$KV.envoy_role_leases.probe", []byte("stored"), natsgo.Context(testnats.Context(t)))
	require.NoError(t, err)
	stored, err := adminJS.GetLastMsg("KV_envoy_role_leases", "$KV.envoy_role_leases.probe")
	require.NoError(t, err)
	require.Equal(t, "stored", string(stored.Data))
	for _, subject := range []string{"$KV.envoy_role_leases.probe", "$JS.API.STREAM.INFO.KV_envoy_role_leases", "notifications.envoy.mailbox.role.INFRA.worker", "envoy.roles.v1.execute", "_INBOX_envoy.role-storage.service.reply", "_INBOX_envoy.listener.listener-a.roleleases.reply"} {
		intakePublishRefused(t, rpc, rpcErrors, subject, nil)
	}
	for _, subject := range []string{"$KV.envoy_role_leases.accounts.moved", "$KV.envoy_role_leases.hold.barrier", "$KV.envoy_role_leases.dropped.rebuilt.1", "$KV.envoy_role_leases.dropped.stream", "_INBOX_envoy.dispatch.dispatch-a.reply", "$JS.API.STREAM.CREATE.KV_envoy_role_leases"} {
		intakePublishRefused(t, storage, storageErrors, subject, nil)
	}
	requireSubscribeRefused(t, "storage", storage, storageErrors, "envoy.roles.v1.read.dispatch.dispatch-b", admin)
	requireSubscribeRefused(t, "rpc", rpc, rpcErrors, "_R_.probe", admin)
}

func roleGrantAnswers(t *testing.T, conn *natsgo.Conn, refusals <-chan error, subject string, body []byte, n int) []*natsgo.Msg {
	t.Helper()
	answers := make(chan *natsgo.Msg, n+1)
	inbox := conn.NewInbox()
	sub, err := conn.ChanSubscribe(inbox, answers)
	require.NoError(t, err)
	defer func() { require.NoError(t, sub.Unsubscribe()) }()
	require.NoError(t, conn.PublishRequest(subject, inbox, body))
	ctx := testnats.Context(t)
	require.NoError(t, conn.FlushWithContext(ctx))
	got := make([]*natsgo.Msg, 0, n)
	for len(got) < n {
		select {
		case msg := <-answers:
			got = append(got, msg)
		case err := <-refusals:
			t.Fatalf("the server refused %s: %v", subject, err)
		case <-ctx.Done():
			t.Fatalf("%s drew %d of %d answers", subject, len(got), n)
		}
	}
	return got
}

func startRoleGrants(t *testing.T) (js natsgo.JetStreamContext, rpc *natsgo.Conn, rpcErrors <-chan error, storage *natsgo.Conn, storageErrors <-chan error) {
	t.Helper()
	rpcSeed, rpcKey := testnats.User(t)
	storeSeed, storeKey := testnats.User(t)
	hub := testnats.StartGranted(t,
		testnats.GrantedUser{Public: rpcKey, Grant: streamNamesServerGrant(natsgrant.RoleRPC())},
		testnats.GrantedUser{Public: storeKey, Grant: streamNamesServerGrant(natsgrant.RoleStorage())},
	)
	admin := testnats.Connect(t, hub.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	rpc, rpcErrors = streamNamesConnection(t, hub.URL(), rpcSeed, "role-rpc", natsgo.CustomInboxPrefix(natsgrant.RoleRPCInbox))
	storage, storageErrors = streamNamesConnection(t, hub.URL(), storeSeed, "role-storage", natsgo.CustomInboxPrefix(natsgrant.RoleStorageInbox))
	return js, rpc, rpcErrors, storage, storageErrors
}

func TestRoleStorageReadsOnlyFanoutReadiness(t *testing.T) {
	const (
		fanout    = "KV_envoy_fanout"
		readiness = "$KV.envoy_fanout.readiness"
		get       = "$JS.API.DIRECT.GET." + fanout + "." + readiness
	)
	js, rpc, rpcErrors, storage, storageErrors := startRoleGrants(t)
	_, err := js.AddStream(&natsgo.StreamConfig{Name: fanout, Subjects: []string{"$KV.envoy_fanout.>"}, Storage: natsgo.MemoryStorage, AllowDirect: true})
	require.NoError(t, err)
	for _, subject := range []string{readiness, "$KV.envoy_fanout.checkpoint.0"} {
		_, err := js.Publish(subject, []byte("value of "+subject))
		require.NoError(t, err)
	}
	intakePublishRefused(t, rpc, rpcErrors, get, nil)
	for _, row := range []struct {
		subject string
		body    any
	}{
		{get + ".extra", nil},
		{"$JS.API.DIRECT.GET." + fanout, map[string]string{"last_by_subj": readiness}},
		{"$JS.API.DIRECT.GET." + fanout + ".$KV.envoy_fanout.checkpoint.0", nil},
		{"$JS.API.STREAM.INFO." + fanout, nil},
		{"$JS.API.STREAM.MSG.GET." + fanout, map[string]string{"last_by_subj": readiness}},
		{readiness, "forged"},
	} {
		intakePublishRefused(t, storage, storageErrors, row.subject, row.body)
	}
	info, err := js.StreamInfo(fanout)
	require.NoError(t, err)
	require.EqualValues(t, 2, info.State.LastSeq, "a refused call wrote fan-out's state")
	answer := roleGrantAnswers(t, storage, storageErrors, get, nil, 1)[0]
	require.Equal(t, readiness, answer.Header.Get("Nats-Subject"))
	require.Equal(t, "value of "+readiness, string(answer.Data))
}

func TestRoleStorageCannotPauseResetOrAcknowledgeAConsumerOfItsBuckets(t *testing.T) {
	const durable = "planted-reader"
	js, _, _, storage, storageErrors := startRoleGrants(t)
	for _, bucket := range []string{"envoy_role_leases", "envoy_role_succession"} {
		t.Run(bucket, func(t *testing.T) {
			stream := "KV_" + bucket
			_, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{"$KV." + bucket + ".>"}, Storage: natsgo.MemoryStorage})
			require.NoError(t, err)
			_, err = js.Publish("$KV."+bucket+".planted", []byte("unacknowledged"))
			require.NoError(t, err)
			config := natsgo.ConsumerConfig{Durable: durable, AckPolicy: natsgo.AckExplicitPolicy, AckWait: time.Hour}
			_, err = js.AddConsumer(stream, &config)
			require.NoError(t, err)
			reader, err := js.PullSubscribe("", durable, natsgo.Bind(stream, durable))
			require.NoError(t, err)
			delivered, err := reader.Fetch(1, natsgo.Context(testnats.Context(t)))
			require.NoError(t, err)
			require.Len(t, delivered, 1)
			before, err := js.ConsumerInfo(stream, durable)
			require.NoError(t, err)
			require.Equal(t, 1, before.NumAckPending)
			for _, row := range []struct {
				subject string
				body    any
			}{
				{"$JS.API.CONSUMER.PAUSE." + stream + "." + durable, map[string]time.Time{"pause_until": time.Now().Add(24 * time.Hour)}},
				{"$JS.API.CONSUMER.RESET." + stream + "." + durable, map[string]uint64{"seq": 1}},
				{"$JS.API.CONSUMER.DURABLE.CREATE." + stream + "." + durable, map[string]any{"stream_name": stream, "config": config}},
				{delivered[0].Reply, nil},
				{"$JS.ACK._.account." + stream + "." + durable + ".1.1.1.1.0", nil},
			} {
				intakePublishRefused(t, storage, storageErrors, row.subject, row.body)
			}
			after, err := js.ConsumerInfo(stream, durable)
			require.NoError(t, err)
			require.Equal(t, before.Config, after.Config)
			require.Equal(t, before.Delivered.Consumer, after.Delivered.Consumer)
			require.Equal(t, before.NumAckPending, after.NumAckPending)
		})
	}
}

func TestRoleStorageMarksCallsUseActualGrants(t *testing.T) {
	const (
		marks      = "KV_envoy_session_marks"
		fanout     = "KV_envoy_fanout"
		ends       = "KV_envoy_session_ends"
		reader     = "envoy-roles-envoy_session_marks"
		fence      = "$KV.envoy_session_marks.roles-fence"
		reconciled = "$KV.envoy_fanout.marks-reconciled"
		lane       = "notifications.envoy.ownerwake.owner"
	)
	js, rpc, rpcErrors, storage, storageErrors := startRoleGrants(t)
	for stream, subject := range map[string]string{
		marks: "$KV.envoy_session_marks.>", fanout: "$KV.envoy_fanout.>", ends: "$KV.envoy_session_ends.>",
		"ENVOY_NOTIFICATIONS": "notifications.envoy.ownerwake.>",
	} {
		_, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: natsgo.MemoryStorage, AllowDirect: true})
		require.NoError(t, err)
	}
	keys := []string{"$KV.envoy_session_marks.mark.ses_a", "$KV.envoy_session_marks.mark.ses_b"}
	for _, subject := range []string{keys[0], keys[1], reconciled, "$KV.envoy_fanout.wake-key", "$KV.envoy_session_ends.end.owner.ses_a"} {
		_, err := js.Publish(subject, []byte("value of "+subject))
		require.NoError(t, err)
	}
	_, err := js.AddConsumer(marks, &natsgo.ConsumerConfig{Durable: reader, FilterSubject: "$KV.envoy_session_marks.mark.>", AckPolicy: natsgo.AckNonePolicy})
	require.NoError(t, err)

	stored := func(stream, subject string) func(*testing.T, []*natsgo.Msg) {
		return func(t *testing.T, answers []*natsgo.Msg) {
			var ack struct {
				Stream   string `json:"stream"`
				Sequence uint64 `json:"seq"`
			}
			require.NoError(t, json.Unmarshal(answers[0].Data, &ack))
			require.Equal(t, stream, ack.Stream)
			message, err := js.GetMsg(stream, ack.Sequence)
			require.NoError(t, err)
			require.Equal(t, subject, message.Subject)
		}
	}
	for _, row := range []struct {
		name, subject, body string
		answers             int
		check               func(*testing.T, []*natsgo.Msg)
	}{
		{"reconciled", "$JS.API.DIRECT.GET." + fanout + "." + reconciled, "", 1, func(t *testing.T, answers []*natsgo.Msg) {
			require.Equal(t, reconciled, answers[0].Header.Get("Nats-Subject"))
			require.Equal(t, "value of "+reconciled, string(answers[0].Data))
		}},
		{"fence", fence, "fence", 1, stored(marks, fence)},
		{"stream-info", "$JS.API.STREAM.INFO." + marks, "", 1, func(t *testing.T, answers []*natsgo.Msg) {
			var info natsgo.StreamInfo
			require.NoError(t, json.Unmarshal(answers[0].Data, &info))
			require.Equal(t, marks, info.Config.Name)
			require.EqualValues(t, 3, info.State.LastSeq)
		}},
		{"leader-walk", "$JS.API.STREAM.MSG.GET." + marks, `{"seq":2,"next_by_subj":"$KV.envoy_session_marks.mark.*"}`, 1, func(t *testing.T, answers []*natsgo.Msg) {
			var got struct {
				Message struct {
					Subject  string `json:"subject"`
					Sequence uint64 `json:"seq"`
				} `json:"message"`
			}
			require.NoError(t, json.Unmarshal(answers[0].Data, &got))
			require.Equal(t, keys[1], got.Message.Subject)
			require.EqualValues(t, 2, got.Message.Sequence)
		}},
		{"fenced-read", "$JS.API.DIRECT.GET." + marks, `{"multi_last":["` + keys[0] + `","` + keys[1] + `"]}`, 3, func(t *testing.T, answers []*natsgo.Msg) {
			for i, key := range keys {
				require.Equal(t, key, answers[i].Header.Get("Nats-Subject"))
				require.Equal(t, "value of "+key, string(answers[i].Data))
			}
			require.Equal(t, "204", answers[2].Header.Get("Status"))
		}},
		{"reader-info", "$JS.API.CONSUMER.INFO." + marks + "." + reader, "", 1, func(t *testing.T, answers []*natsgo.Msg) {
			var info natsgo.ConsumerInfo
			require.NoError(t, json.Unmarshal(answers[0].Data, &info))
			require.Equal(t, reader, info.Name)
			require.EqualValues(t, 2, info.NumPending)
		}},
		{"reader-next", "$JS.API.CONSUMER.MSG.NEXT." + marks + "." + reader, `{"batch":2,"no_wait":true}`, 2, func(t *testing.T, answers []*natsgo.Msg) {
			for i, key := range keys {
				require.Equal(t, "value of "+key, string(answers[i].Data))
			}
		}},
		{"owner-wake", lane, "wake", 1, stored("ENVOY_NOTIFICATIONS", lane)},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.check(t, roleGrantAnswers(t, storage, storageErrors, row.subject, []byte(row.body), row.answers))
			intakePublishRefused(t, rpc, rpcErrors, row.subject, row.body)
		})
	}

	type state struct {
		sequences            [4]uint64
		consumers, delivered int
	}
	read := func() state {
		var got state
		for i, stream := range []string{marks, fanout, ends, "ENVOY_NOTIFICATIONS"} {
			info, err := js.StreamInfo(stream)
			require.NoError(t, err)
			got.sequences[i] = info.State.LastSeq
			got.consumers += info.State.Consumers
		}
		position, err := js.ConsumerInfo(marks, reader)
		require.NoError(t, err)
		got.delivered = int(position.Delivered.Consumer)
		return got
	}
	before := read()
	require.Equal(t, state{sequences: [4]uint64{3, 2, 1, 1}, consumers: 1, delivered: 2}, before)
	create := func(name string) map[string]any {
		return map[string]any{"stream_name": marks, "config": natsgo.ConsumerConfig{Name: name, AckPolicy: natsgo.AckNonePolicy}}
	}
	last := func(subject string) map[string]string { return map[string]string{"last_by_subj": subject} }
	for _, row := range []struct {
		subject string
		body    any
	}{
		{"$JS.API.STREAM.INFO." + fanout, nil},
		{"$JS.API.STREAM.MSG.GET." + fanout, last(reconciled)},
		{"$JS.API.DIRECT.GET." + fanout, last(reconciled)},
		{"$JS.API.DIRECT.GET." + fanout + ".$KV.envoy_fanout.wake-key", nil},
		{"$JS.API.DIRECT.GET." + fanout + ".$KV.envoy_fanout.checkpoint.0", nil},
		{reconciled, "forged"},
		{keys[0], "forged"},
		{"$KV.envoy_session_marks.held.ses_a", "forged"},
		{"$KV.envoy_session_marks.reconcile-gen", "forged"},
		{"$KV.envoy_session_marks.hold.barrier", "forged"},
		{"$JS.API.CONSUMER.CREATE." + marks + ".rogue", create("rogue")},
		{"$JS.API.CONSUMER.CREATE." + marks + "." + reader, create(reader)},
		{"$JS.API.CONSUMER.RESET." + marks + "." + reader, map[string]uint64{"seq": 1}},
		{"$JS.API.CONSUMER.DELETE." + marks + "." + reader, nil},
		{"$JS.ACK." + marks + "." + reader + ".1.1.1.1.0", nil},
		{"$JS.API.STREAM.INFO." + ends, nil},
		{"$JS.API.STREAM.MSG.GET." + ends, last("$KV.envoy_session_ends.end.owner.ses_a")},
		{"$JS.API.DIRECT.GET." + ends, last("$KV.envoy_session_ends.end.owner.ses_a")},
		{"$KV.envoy_session_ends.end.owner.ses_a", "forged"},
		{lane + ".extra", "forged"},
	} {
		intakePublishRefused(t, storage, storageErrors, row.subject, row.body)
	}
	require.Equal(t, before, read(), "a refused call changed a store")
}

func TestListenerClaimReleaseRequestsUseActualGrants(t *testing.T) {
	const machine = "listener.a"
	contextID := strings.Repeat("a", 64)
	edgeGrant, err := natsgrant.Edge(machine, []string{"PRIV"})
	require.NoError(t, err)
	rpcSeed, rpcKey := testnats.User(t)
	users := []testnats.GrantedUser{{Public: rpcKey, Grant: streamNamesServerGrant(natsgrant.RoleRPC())}}
	seeds := map[string]string{}
	for name, grant := range map[string]natsgrant.Permissions{
		"listener":              natsgrant.Listener(machine),
		"listener-host":         natsgrant.ListenerHost(machine),
		"webhook-listener":      natsgrant.WebhookListener(machine),
		"webhook-listener-host": natsgrant.WebhookListenerHost(machine),
		"edge":                  edgeGrant,
		"host":                  natsgrant.Host(machine),
		"dispatch":              natsgrant.Dispatch(machine),
	} {
		seed, key := testnats.User(t)
		seeds[name] = seed
		users = append(users, testnats.GrantedUser{Public: key, Grant: streamNamesServerGrant(grant)})
	}
	for name, grant := range map[string]natsgrant.Permissions{
		"broad-webhook-listener":      natsgrant.WebhookListener(machine),
		"broad-webhook-listener-host": natsgrant.WebhookListenerHost(machine),
	} {
		grant.Publish = append(grant.Publish, "envoy.roles.v1.claim.listener.>")
		seed, key := testnats.User(t)
		seeds[name] = seed
		users = append(users, testnats.GrantedUser{Public: key, Grant: streamNamesServerGrant(grant)})
	}
	hub := testnats.StartGranted(t, users...)
	rpc, rpcErrors := streamNamesConnection(t, hub.URL(), rpcSeed, "role-rpc", natsgo.CustomInboxPrefix(natsgrant.RoleRPCInbox))
	requests := make(chan *natsgo.Msg, 8)
	for _, verb := range []string{"claim", "release"} {
		_, err := rpc.ChanSubscribe("envoy.roles.v1."+verb+".listener.*.*", requests)
		require.NoError(t, err)
	}
	require.NoError(t, rpc.FlushWithContext(testnats.Context(t)))
	select {
	case err := <-rpcErrors:
		t.Fatalf("the server refused role-rpc claim/release subscription: %v", err)
	default:
	}
	for _, name := range []string{"listener", "listener-host", "webhook-listener", "webhook-listener-host", "edge", "host", "dispatch"} {
		t.Run(name, func(t *testing.T) {
			conn, refusals := streamNamesConnection(t, hub.URL(), seeds[name], name)
			for _, verb := range []string{"claim", "release"} {
				subject := "envoy.roles.v1." + verb + ".listener.listener%2Ea." + contextID
				if name == "host" || name == "dispatch" {
					intakePublishRefused(t, conn, refusals, subject, nil)
				} else {
					require.NoError(t, conn.Publish(subject, []byte(name)))
					select {
					case request := <-requests:
						require.Equal(t, subject, request.Subject)
						require.Equal(t, name, string(request.Data))
					case err := <-rpcErrors:
						t.Fatalf("the server sent role-rpc error during %s's %s: %v", name, subject, err)
					case err := <-refusals:
						t.Fatalf("the server refused %s's %s: %v", name, subject, err)
					case <-testnats.Context(t).Done():
						t.Fatalf("the role RPC identity did not receive %s's %s", name, subject)
					}
				}
				for _, wrong := range []string{
					"envoy.roles.v1." + verb + ".listener.other." + contextID,
					subject + ".extra",
					"envoy.roles.v1." + verb + ".session.listener%2Ea." + contextID,
				} {
					intakePublishRefused(t, conn, refusals, wrong, nil)
				}
			}
			intakePublishRefused(t, conn, refusals, natsgrant.RoleStorageInbox+".reply", nil)
			if name != "listener" && name != "listener-host" {
				admin := testnats.Connect(t, hub.AdminURL)
				t.Cleanup(admin.Close)
				requireSubscribeRefused(t, name, conn, refusals, native.RoleExecuteSubject, admin)
			}
		})
	}
	for _, name := range []string{"broad-webhook-listener", "broad-webhook-listener-host"} {
		t.Run(name, func(t *testing.T) {
			conn, refusals := streamNamesConnection(t, hub.URL(), seeds[name], name)
			subject := "envoy.roles.v1.claim.listener.other." + contextID
			require.NoError(t, conn.Publish(subject, []byte(name)))
			select {
			case request := <-requests:
				require.Equal(t, subject, request.Subject)
				require.Equal(t, name, string(request.Data))
			case err := <-rpcErrors:
				t.Fatalf("the role RPC control failed: %v", err)
			case err := <-refusals:
				t.Fatalf("the broad claim grant did not remove the own-id boundary: %v", err)
			case <-testnats.Context(t).Done():
				t.Fatal("the broad claim grant did not reach the other listener's subject")
			}
		})
	}
}
