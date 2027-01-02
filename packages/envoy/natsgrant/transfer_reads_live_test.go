//go:build unix

package natsgrant_test

import (
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestEachListenerReadsARecordOfAMoveAndTheSharedLoginHearsNone(t *testing.T) {
	t.Parallel()
	const (
		machine = "reads-records"
		stream  = "KV_" + native.TransfersBucket
		keys    = "$KV." + native.TransfersBucket + "."
	)
	shared := natsgrant.FamilyDeny(natsgrant.Host(machine), natsgrant.FamilyGrantHost)
	listeners := []struct {
		name  string
		grant natsgrant.Permissions
		seed  string
	}{
		{name: "listener", grant: natsgrant.FamilyDeny(natsgrant.Listener(machine, storeWords), natsgrant.FamilyGrantListener)},
		{name: "webhook listener", grant: natsgrant.FamilyDeny(natsgrant.WebhookListener(machine, storeWords), natsgrant.FamilyGrantListener)},
		{name: "listener beside Dispatch", grant: natsgrant.FamilyDeny(natsgrant.DispatchListener(machine, storeWords), natsgrant.FamilyGrantDispatchListener)},
	}
	hostSeed, hostKey := testnats.User(t)
	users := []testnats.GrantedUser{{Public: hostKey, Grant: streamNamesServerGrant(shared)}}
	for i := range listeners {
		seed, public := testnats.User(t)
		listeners[i].seed, users = seed, append(users, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(listeners[i].grant)})
	}
	server := testnats.StartGranted(t, users...)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	records, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: native.TransfersBucket, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	_, err = records.Put("ses_a", []byte("one"))
	require.NoError(t, err)

	host, _ := streamNamesConnection(t, server.URL(), hostSeed, "host")
	heard := make(chan *natsgo.Msg, 1024)
	for _, rule := range shared.Subscribe {
		subject, queue, queued := strings.Cut(rule, " ")
		if queued {
			_, err = host.ChanQueueSubscribe(subject, queue, heard)
		} else {
			_, err = host.ChanSubscribe(subject, heard)
		}
		require.NoError(t, err, rule)
	}
	require.NoError(t, host.Flush())
	hears := func(from *natsgo.Conn) (subjects []string) {
		t.Helper()
		const marks = "_INBOX.mark."
		mark := marks + nuid.Next()
		require.NoError(t, from.Flush())
		require.NoError(t, admin.Publish(mark, nil))
		for {
			switch subject := testwait.Receive(t, "the mark after the reads", heard).Subject; {
			case subject == mark:
				return subjects
			case !strings.HasPrefix(subject, marks):
				subjects = append(subjects, subject)
			}
		}
	}
	for _, listener := range listeners {
		client, err := bus.Connect([]string{server.URL()}, bus.WithName(listener.name), bus.WithEnvironment(testnats.SeedOnly(listener.seed)))
		require.NoError(t, err)
		t.Cleanup(client.Close)
		hears(client.Conn)
		ctx, api := testnats.Context(t), bus.TransferReads(client)
		last, err := bus.LastValue(ctx, api, stream, keys+"ses_a", "test")
		require.NoError(t, err, listener.name)
		require.Equal(t, "one", string(last.Data), listener.name)
		listed, err := bus.ListSubjects(ctx, api, stream, keys+">")
		require.NoError(t, err, listener.name)
		require.Equal(t, []string{keys + "ses_a"}, listed, listener.name)
		require.Empty(t, hears(client.Conn), "what the shared login heard while the %s read", listener.name)
	}
	_, err = admin.RequestWithContext(testnats.Context(t), "$JS.API.STREAM.INFO."+stream, nil)
	require.NoError(t, err)
	require.NotEmpty(t, hears(admin), "a read on the ordinary inbox reaches the shared login, so it listens")
}
