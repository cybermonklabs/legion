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
		seed    string
	}{
		{name: "listener", grant: streamNamesServerGrant(natsgrant.Listener(machine))},
		{name: "listener host", grant: streamNamesServerGrant(natsgrant.ListenerHost(machine))},
		{name: "webhook", grant: streamNamesServerGrant(natsgrant.WebhookListener(machine))},
		{name: "webhook host", grant: streamNamesServerGrant(natsgrant.WebhookListenerHost(machine))},
		{name: "host", grant: streamNamesServerGrant(natsgrant.Host(machine))},
		{name: "static listener fixture", grant: testnats.ListenerGrant(t, machine)},
		{name: "static host fixture", grant: testnats.HostGrant(t, machine)},
		{name: "edge", grant: streamNamesServerGrant(edge), options: []bus.ConnectOption{
			bus.WithInboxPrefix(natsgrant.EdgeInboxPrefix(machine)), bus.WithStreamMessageReads(),
		}},
	}
	dispatchSeed, dispatchKey := testnats.User(t)
	dispatchGrant := natsgrant.Dispatch(machine)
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
	refusedGrant := natsgrant.Listener(machine)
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
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(testnats.Context(t), time.Second)
			defer cancel()
			reader, err := bus.Connect([]string{server.URL()}, append([]bus.ConnectOption{
				bus.WithName(row.name), bus.WithEnvironment(testnats.SeedOnly(row.seed)),
			}, row.options...)...)
			require.NoError(t, err)
			t.Cleanup(reader.Close)
			entry, err := bus.ReadPrivacyAnswer(ctx, reader)
			require.NoError(t, err)
			require.Equal(t, bus.LeaderPut, entry.Kind)
			require.Equal(t, current, entry.Revision)
			require.Equal(t, "restricted", string(entry.Value))
			_, err = bus.WritePrivacyAnswer(ctx, reader, bus.PrivacyAnswerOpen, nil)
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
	old, err := bus.ConnectPrivateProjects([]string{server.URL()}, bus.WithEnvironment(func(key string) (string, bool) {
		return dispatchSeed, key == bus.NkeySeedEnvVar
	}))
	require.NoError(t, err)
	t.Cleanup(old.Close)
	_, err = old.Sync(ctx, func(context.Context) ([]string, error) { return []string{"PRIV"}, nil })
	require.NoError(t, err)
	_, err = old.Sync(ctx, func(context.Context) ([]string, error) { return nil, nil })
	require.NoError(t, err)
	entry, err := bus.ReadPrivacyAnswer(ctx, writer)
	require.NoError(t, err)
	require.Equal(t, bus.LeaderPut, entry.Kind)
	require.Equal(t, current, entry.Revision)
	require.Equal(t, "restricted", string(entry.Value))
}

// TestAHostForgesNoReadOfThePrivacyAnswer: under its own grant a host has the server deliver a stored leader answer that
// says open on the shared inbox of a listener's connection, while the bucket holds restricted. The read through nats.go's
// own request takes some of them, which shows that the forgeries arrive while a read waits.
// Control: let ReadPrivacyAnswer ask through nats.go's request.
func TestAHostForgesNoReadOfThePrivacyAnswer(t *testing.T) {
	t.Parallel()
	const machine = "forged-answer"
	hostSeed, hostKey := testnats.User(t)
	listenerSeed, listenerKey := testnats.User(t)
	dispatchSeed, dispatchKey := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: hostKey, Grant: streamNamesServerGrant(natsgrant.Host(machine))},
		testnats.GrantedUser{Public: listenerKey, Grant: streamNamesServerGrant(natsgrant.Listener(machine))},
		testnats.GrantedUser{Public: dispatchKey, Grant: streamNamesServerGrant(natsgrant.Dispatch(machine))},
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
	stored, err := bus.WritePrivacyAnswer(testnats.Context(t), privateProjectsClient(t, server.URL(), dispatchSeed, "dispatch"), bus.PrivacyAnswerRestricted, nil)
	require.NoError(t, err)
	listener := privateProjectsClient(t, server.URL(), listenerSeed, "listener")
	host, _ := streamNamesConnection(t, server.URL(), hostSeed, "host")
	require.NotZero(t, bustest.RequireNoForgedPrivacyAnswer(t, listener, host, stored), "no forged answer reached a read of the listener, so the test proves nothing")
}
