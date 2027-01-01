//go:build unix

package natsgrant_test

import (
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

// TestProbeTheSharedLoginHearsNoReadOfTheListenersOwnCode: the shared login listens on each subject that it may
// subscribe to, while the calls that a listener makes for a record and for its scan run under the listeners' grants.
func TestProbeTheSharedLoginHearsNoReadOfTheListenersOwnCode(t *testing.T) {
	t.Parallel()
	const (
		machine = "reads-records"
		stream  = "KV_" + native.TransfersBucket
		keys    = "$KV." + native.TransfersBucket + "."
		words   = "the-words-of-a-record"
	)
	edge, err := natsgrant.Edge(machine, []string{"ACME"})
	require.NoError(t, err)
	rows := []struct {
		name    string
		grant   natsgrant.Permissions
		reads   func(*bus.Client) bus.JetStreamAPI
		options []bus.ConnectOption
	}{
		{name: "listener", grant: natsgrant.Listener(machine, storeWords), reads: bus.TransferReads},
		{name: "listener host", grant: natsgrant.ListenerHost(machine, storeWords), reads: bus.TransferReads},
		{name: "edge", grant: edge, reads: bus.TransferReadsOnOwnInbox, options: []bus.ConnectOption{
			bus.WithInboxPrefix(natsgrant.EdgeInboxPrefix(machine)), bus.WithStreamMessageReads(),
		}},
		{name: "host", grant: natsgrant.Host(machine)},
	}
	seeds := map[string]string{}
	var users []testnats.GrantedUser
	for _, row := range rows {
		seed, public := testnats.User(t)
		seeds[row.name] = seed
		users = append(users, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(row.grant)})
	}
	server := testnats.StartGranted(t, users...)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	records, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: native.TransfersBucket, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	_, err = records.Put("ses_a", []byte(words))
	require.NoError(t, err)

	host, _ := streamNamesConnection(t, server.URL(), seeds["host"], "host")
	var ears []*natsgo.Subscription
	for _, rule := range natsgrant.Host(machine).Subscribe {
		subject, queue, _ := strings.Cut(rule, " ")
		ear, err := host.QueueSubscribeSync(subject, queue)
		if queue == "" {
			ear, err = host.SubscribeSync(subject)
		}
		require.NoError(t, err, rule)
		ears = append(ears, ear)
	}
	require.NoError(t, host.Flush())
	t.Logf("the shared login listens on %d subjects: %q", len(ears), natsgrant.Host(machine).Subscribe)
	var client *bus.Client
	hear := func() []*natsgo.Msg {
		require.NoError(t, client.Conn.Flush())
		require.NoError(t, admin.Flush())
		require.NoError(t, host.Flush())
		var heard []*natsgo.Msg
		for _, ear := range ears {
			waiting, _, err := ear.Pending()
			require.NoError(t, err)
			for range waiting {
				msg, err := ear.NextMsgWithContext(testnats.Context(t))
				require.NoError(t, err)
				heard = append(heard, msg)
			}
		}
		return heard
	}
	for _, row := range rows[:3] {
		var err error
		client, err = bus.Connect([]string{server.URL()}, append([]bus.ConnectOption{
			bus.WithName(row.name), bus.WithEnvironment(testnats.SeedOnly(seeds[row.name])),
		}, row.options...)...)
		require.NoError(t, err)
		t.Cleanup(client.Close)
		for _, msg := range hear() {
			t.Logf("when the %s connected, before any read, the shared login heard %s: %s", row.name, msg.Subject, msg.Data)
			require.NotContains(t, string(msg.Data), words, row.name)
			require.NotContains(t, string(msg.Data), native.TransfersBucket, row.name)
		}
		ctx, api := testnats.Context(t), row.reads(client)
		last, err := bus.LastValue(ctx, api, stream, keys+"ses_a", "test")
		require.NoError(t, err, row.name)
		require.Equal(t, words, string(last.Data), row.name)
		_, err = bus.NextValue(ctx, api, stream, keys+">", 1)
		require.NoError(t, err, row.name)
		_, err = bus.ListSubjects(ctx, api, stream, keys+">")
		require.NoError(t, err, row.name)
		_, _ = bus.ReadStreamSummary(ctx, api, stream)
		heard := hear()
		for _, msg := range heard {
			t.Errorf("WRONG while the %s read, the shared login heard %s: %.120s", row.name, msg.Subject, msg.Data)
		}
		t.Logf("while the %s read, the shared login heard %d messages", row.name, len(heard))
	}
}
