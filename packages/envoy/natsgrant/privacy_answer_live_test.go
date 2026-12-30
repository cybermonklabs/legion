//go:build unix

package natsgrant_test

import (
	"context"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestEveryListenerModeReadsThePrivacyAnswerButOnlyDispatchWritesIt(t *testing.T) {
	t.Parallel()
	const machine = "privacy-answer"
	edge, err := natsgrant.Edge(machine, []string{"PRIV"})
	require.NoError(t, err)
	rows := []struct {
		name    string
		grant   testnats.Grant
		options []bus.ConnectOption
		read    func(context.Context, *bus.Client) (bus.LeaderEntry, error)
		seed    string
	}{
		{name: "listener", grant: streamNamesServerGrant(natsgrant.Listener(machine, storeWords)), read: bus.ReadPrivacyAnswer},
		{name: "listener host", grant: streamNamesServerGrant(natsgrant.ListenerHost(machine, storeWords)), read: bus.ReadPrivacyAnswer},
		{name: "webhook", grant: streamNamesServerGrant(natsgrant.WebhookListener(machine, storeWords)), read: bus.ReadPrivacyAnswer},
		{name: "webhook host", grant: streamNamesServerGrant(natsgrant.WebhookListenerHost(machine, storeWords)), read: bus.ReadPrivacyAnswer},
		{name: "host", grant: streamNamesServerGrant(natsgrant.Host(machine)), read: bus.ReadPrivacyAnswerOnOwnInbox},
		{name: "static listener fixture", grant: testnats.ListenerGrant(t, machine), read: bus.ReadPrivacyAnswer},
		{name: "static host fixture", grant: testnats.HostGrant(t, machine), read: bus.ReadPrivacyAnswerOnOwnInbox},
		{name: "edge", grant: streamNamesServerGrant(edge), read: bus.ReadPrivacyAnswerOnOwnInbox, options: []bus.ConnectOption{
			bus.WithInboxPrefix(natsgrant.EdgeInboxPrefix(machine)), bus.WithStreamMessageReads(),
		}},
	}
	dispatchSeed, dispatchKey := testnats.User(t)
	dispatchGrant := natsgrant.Dispatch(machine, storeWords)
	dispatchGrant.Publish = append(dispatchGrant.Publish, natsgrant.PrivateProjectsWrite()...)
	users := []testnats.GrantedUser{{Public: dispatchKey, Grant: streamNamesServerGrant(dispatchGrant)}}
	for i := range rows {
		seed, key := testnats.User(t)
		rows[i].seed = seed
		users = append(users, testnats.GrantedUser{Public: key, Grant: rows[i].grant})
	}
	sessionSeed, sessionKey := testnats.User(t)
	session, err := natsgrant.Session("privacy-session")
	require.NoError(t, err)
	users = append(users, testnats.GrantedUser{Public: sessionKey, Grant: streamNamesServerGrant(session)})
	refusedSeed, refusedKey := testnats.User(t)
	refusedGrant := natsgrant.Listener(machine, storeWords)
	refusedGrant.Publish = slices.DeleteFunc(refusedGrant.Publish, func(subject string) bool {
		return subject == "$JS.API.STREAM.MSG.GET.KV_envoy_privacy_answer"
	})
	users = append(users, testnats.GrantedUser{Public: refusedKey, Grant: streamNamesServerGrant(refusedGrant)})
	server := testnats.StartGranted(t, users...)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	for _, store := range topology.Declared() {
		if store.Bucket != nil && store.Bucket.Bucket == bus.PrivacyAnswerBucket {
			cfg := *store.Bucket
			cfg.Replicas, cfg.Storage = 1, natsgo.MemoryStorage
			_, err = js.CreateKeyValue(&cfg)
			require.NoError(t, err)
		}
	}
	info, err := js.StreamInfo("KV_" + bus.PrivacyAnswerBucket)
	require.NoError(t, err)
	require.Zero(t, info.Config.MaxAge, "the privacy answer must not expire")
	require.Equal(t, []string{"$KV.envoy_privacy_answer.>"}, info.Config.Subjects)
	ctx := testnats.Context(t)
	readers := make([]*bus.Client, len(rows))
	for i, row := range rows {
		readers[i], err = bus.Connect([]string{server.URL()}, append([]bus.ConnectOption{
			bus.WithName(row.name), bus.WithEnvironment(testnats.SeedOnly(row.seed)),
		}, row.options...)...)
		require.NoError(t, err)
		t.Cleanup(readers[i].Close)
		entry, err := row.read(ctx, readers[i])
		require.NoError(t, err, "%s reads a bucket that holds no answer", row.name)
		require.Equal(t, bus.LeaderAbsent, entry.Kind, "%s reads a bucket that holds no answer", row.name)
	}
	writer := privateProjectsClient(t, server.URL(), dispatchSeed, "dispatch")
	zero := uint64(0)
	first, err := bus.WritePrivacyAnswer(ctx, writer, bus.PrivacyAnswerRestricted, &zero)
	require.NoError(t, err)
	second, err := bus.WritePrivacyAnswer(ctx, writer, bus.PrivacyAnswerOpen, &first)
	require.NoError(t, err)
	_, err = bus.WritePrivacyAnswer(ctx, writer, bus.PrivacyAnswerRestricted, &first)
	require.True(t, bus.IsCASConflict(err), "stale Dispatch CAS: %v", err)
	current, err := bus.WritePrivacyAnswer(ctx, writer, bus.PrivacyAnswerRestricted, nil)
	require.NoError(t, err)
	require.Greater(t, current, second)
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(testnats.Context(t), time.Second)
			defer cancel()
			entry, err := row.read(ctx, readers[i])
			require.NoError(t, err)
			require.Equal(t, bus.LeaderPut, entry.Kind)
			require.Equal(t, current, entry.Revision)
			require.Equal(t, "restricted", string(entry.Value))
			_, err = bus.WritePrivacyAnswer(ctx, readers[i], bus.PrivacyAnswerOpen, nil)
			requireRefused(t, err, "$KV.envoy_privacy_answer.answer", row.name)
		})
	}
	refusedReader := privateProjectsClient(t, server.URL(), refusedSeed, "refused leader reader")
	_, err = bus.ReadPrivacyAnswer(ctx, refusedReader)
	requireRefused(t, err, "$JS.API.STREAM.MSG.GET.KV_envoy_privacy_answer", "a refused leader read is not absence")
	_, err = writer.APIRequester().RequestWithContext(ctx, "$KV.envoy_privacy_answer.other", []byte("open"))
	requireRefused(t, err, "$KV.envoy_privacy_answer.other", "Dispatch outside the answer key")
	intruder, refusals := streamNamesConnection(t, server.URL(), sessionSeed, "session")
	for _, subject := range []string{"$JS.API.STREAM.INFO.KV_envoy_privacy_answer", "$JS.API.STREAM.MSG.GET.KV_envoy_privacy_answer", "$KV.envoy_privacy_answer.answer"} {
		require.NoError(t, intruder.Publish(subject, []byte(`{"last_by_subj":"$KV.envoy_privacy_answer.answer"}`)))
		require.NoError(t, intruder.Flush())
		denied := testwait.Receive(t, "the session's denied privacy access", refusals)
		require.ErrorContains(t, denied, "Permissions Violation")
		require.ErrorContains(t, denied, subject)
	}
	require.NoError(t, bustest.ProvisionPrivateProjects(js, 1))
	old, err := bus.ConnectPrivateProjects([]string{server.URL()}, bus.WithEnvironment(testnats.SeedOnly(dispatchSeed)))
	require.NoError(t, err)
	t.Cleanup(old.Close)
	newestSwitch := func(revision int64, state string) bus.ReadPrivacy {
		return func(context.Context, map[string]int64) (map[string]bus.ProjectPrivacy, error) {
			return map[string]bus.ProjectPrivacy{"PRIV": {Explained: true, Newest: revision, NewestState: state}}, nil
		}
	}
	prepared := func(context.Context, []bus.MissingProject) (map[string]bus.ProjectPrivacy, error) {
		return newestSwitch(1, "committed")(ctx, nil)
	}
	synced, err := old.Sync(ctx, newestSwitch(1, "committed"), prepared)
	require.NoError(t, err)
	require.Equal(t, []string{"PRIV"}, synced.Put)
	synced, err = old.Sync(ctx, newestSwitch(2, "cancelled"))
	require.NoError(t, err)
	require.Equal(t, []string{"PRIV"}, synced.Deleted)
	entry, err := bus.ReadPrivacyAnswer(ctx, writer)
	require.NoError(t, err)
	require.Equal(t, bus.LeaderPut, entry.Kind)
	require.Equal(t, current, entry.Revision)
	require.Equal(t, "restricted", string(entry.Value))
}

type privacyAnswerHub struct {
	host               *natsgo.Conn
	refusals           <-chan error
	listener, dispatch *bus.Client
}

func newPrivacyAnswerHub(t *testing.T, machine string) privacyAnswerHub {
	t.Helper()
	hostSeed, hostKey := testnats.User(t)
	listenerSeed, listenerKey := testnats.User(t)
	dispatchSeed, dispatchKey := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: hostKey, Grant: streamNamesServerGrant(natsgrant.Host(machine))},
		testnats.GrantedUser{Public: listenerKey, Grant: streamNamesServerGrant(natsgrant.Listener(machine, storeWords))},
		testnats.GrantedUser{Public: dispatchKey, Grant: streamNamesServerGrant(natsgrant.Dispatch(machine, storeWords))},
	)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	for _, bucket := range []string{bus.PrivacyAnswerBucket, bus.InterestBucket} {
		_, err = js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bucket, Storage: natsgo.MemoryStorage})
		require.NoError(t, err)
	}
	hub := privacyAnswerHub{
		listener: privateProjectsClient(t, server.URL(), listenerSeed, "listener"), dispatch: privateProjectsClient(t, server.URL(), dispatchSeed, "dispatch"),
	}
	hub.host, hub.refusals = streamNamesConnection(t, server.URL(), hostSeed, "host")
	return hub
}

// TestAHostForgesNoReadOfThePrivacyAnswer: under its own grant a host has the server deliver a stored leader answer that
// says open on the shared inbox of a listener's connection, while the bucket holds restricted. The read through nats.go's
// own request takes some of them, which shows that the forgeries arrive while a read waits.
// Control: let ReadPrivacyAnswer ask through nats.go's request.
func TestAHostForgesNoReadOfThePrivacyAnswer(t *testing.T) {
	t.Parallel()
	hub := newPrivacyAnswerHub(t, "forged-answer")
	stored, err := bus.WritePrivacyAnswer(testnats.Context(t), hub.dispatch, bus.PrivacyAnswerRestricted, nil)
	require.NoError(t, err)
	require.NotZero(t, bustest.RequireNoForgedPrivacyAnswer(t, hub.listener, hub.host, stored), "no forged answer reached a read of the listener, so the test proves nothing")
}

// TestAHostReachesNoAddressOfThePrivacyAnswer: a client that sees the address of a read or a write can answer there before
// the server's own answer has come to the asker. The direct get shows that it needs no publish right for that: the server
// answers it with what the host stored, on whatever address the host names.
// Control: give listenerGrant the subscription to bus.PrivacyAnswerReplyPrefix, or let ReadPrivacyAnswer or
// WritePrivacyAnswer take an address under the connection's own inbox.
func TestAHostReachesNoAddressOfThePrivacyAnswer(t *testing.T) {
	t.Parallel()
	hub := newPrivacyAnswerHub(t, "watched-answer")
	ctx := testnats.Context(t)
	const known = bus.PrivacyAnswerReplyPrefix + "known"
	for what, attempt := range map[string]func() error{
		"publish on one address":     func() error { return hub.host.Publish(known, []byte("forged")) },
		"subscribe to every address": func() error { _, err := hub.host.SubscribeSync(bus.PrivacyAnswerReplyPrefix + ">"); return err },
		"subscribe to every reply under the root": func() error {
			_, err := hub.host.SubscribeSync(natsgrant.ReplyRoot + ".>")
			return err
		},
	} {
		require.NoError(t, attempt())
		require.NoError(t, hub.host.Flush())
		require.ErrorContains(t, testwait.Receive(t, "the host's denied "+what, hub.refusals), "Permissions Violation", what)
	}

	waiting, err := hub.listener.Connection().SubscribeSync(known)
	require.NoError(t, err)
	require.NoError(t, hub.listener.Connection().Flush())
	_, err = hub.host.RequestWithContext(ctx, "$KV."+bus.InterestBucket+".forged", []byte("forged"))
	require.NoError(t, err)
	require.NoError(t, hub.host.PublishRequest("$JS.API.DIRECT.GET.KV_"+bus.InterestBucket+".$KV."+bus.InterestBucket+".forged", known, nil))
	forged, err := waiting.NextMsgWithContext(ctx)
	require.NoError(t, err)
	require.Equal(t, known, forged.Subject)
	require.Equal(t, "forged", string(forged.Data))

	seen, err := hub.host.SubscribeSync("_INBOX.>")
	require.NoError(t, err)
	require.NoError(t, hub.host.Flush())
	sees := func(ask func()) int {
		t.Helper()
		ask()
		require.NoError(t, hub.dispatch.Connection().Flush())
		require.NoError(t, hub.listener.Connection().Flush())
		require.NoError(t, hub.host.Flush())
		count, _, err := seen.Pending()
		require.NoError(t, err)
		for range count {
			_, err := seen.NextMsgWithContext(ctx)
			require.NoError(t, err)
		}
		return count
	}
	require.Zero(t, sees(func() {
		entry, err := bus.ReadPrivacyAnswer(ctx, hub.listener)
		require.NoError(t, err)
		require.Equal(t, bus.LeaderAbsent, entry.Kind)
		_, err = bus.WritePrivacyAnswer(ctx, hub.dispatch, bus.PrivacyAnswerRestricted, nil)
		require.NoError(t, err)
		for _, client := range []*bus.Client{hub.listener, hub.dispatch} {
			entry, err := bus.ReadPrivacyAnswer(ctx, client)
			require.NoError(t, err)
			require.Equal(t, bus.PrivacyAnswerRestricted, string(entry.Value))
		}
	}), "answers of the server that the host saw")
	require.NotZero(t, sees(func() {
		_, err := bus.ReadPrivacyAnswerOnOwnInbox(ctx, hub.listener)
		require.NoError(t, err)
	}), "the host sees a read on an ordinary inbox, else the count before it proves nothing")
}
