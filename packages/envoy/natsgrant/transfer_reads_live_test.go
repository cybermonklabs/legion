//go:build unix

package natsgrant_test

import (
	"encoding/json"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

// TestAHostReachesNoAddressOfARecordOfAMove: the server's answers to a listener, to Dispatch and to an edge listener about
// a record reach no subscription that a host may make. The read that asks on the ordinary inbox shows what a host hears there.
// Control: give listenerGrant the subscription to bus.TransferReplyPrefix.
func TestAHostReachesNoAddressOfARecordOfAMove(t *testing.T) {
	t.Parallel()
	const (
		machine = "watched-record"
		stream  = "KV_" + native.TransfersBucket
		record  = "the record of ses_a"
		known   = bus.TransferReplyPrefix + "known"
	)
	edgeGrant, err := natsgrant.Edge(machine, []string{"ACME"})
	require.NoError(t, err)
	seeds := map[string]string{}
	var users []testnats.GrantedUser
	for name, grant := range map[string]natsgrant.Permissions{
		"host": natsgrant.Host(machine), "listener": natsgrant.Listener(machine), "dispatch": natsgrant.Dispatch(machine), "edge": edgeGrant,
	} {
		seed, public := testnats.User(t)
		seeds[name] = seed
		users = append(users, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(grant)})
	}
	server := testnats.StartGranted(t, users...)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	records, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: native.TransfersBucket, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	_, err = records.Put("ses_a", []byte(record))
	require.NoError(t, err)

	host, refusals := streamNamesConnection(t, server.URL(), seeds["host"], "host")
	for what, attempt := range map[string]func() error{
		"publish on one address":     func() error { return host.Publish(known, []byte("forged")) },
		"subscribe to every address": func() error { _, err := host.SubscribeSync(bus.TransferReplyPrefix + ">"); return err },
	} {
		require.NoError(t, attempt())
		require.NoError(t, host.Flush())
		require.ErrorContains(t, testwait.Receive(t, "the host's denied "+what, refusals), "Permissions Violation", what)
	}
	seen, err := host.SubscribeSync("_INBOX.>")
	require.NoError(t, err)
	require.NoError(t, host.Flush())

	for _, asker := range []struct {
		login, reply string
		hears        int
	}{
		{"listener", known, 0},
		{"dispatch", known, 0},
		{"edge", natsgrant.EdgeInboxPrefix(machine) + ".known", 0},
		{"listener", "_INBOX.known", 1},
	} {
		conn, _ := streamNamesConnection(t, server.URL(), seeds[asker.login], asker.login)
		answers, err := conn.SubscribeSync(asker.reply)
		require.NoError(t, err)
		require.NoError(t, conn.PublishRequest("$JS.API.STREAM.MSG.GET."+stream, asker.reply, []byte(`{"last_by_subj":"$KV.`+native.TransfersBucket+`.ses_a"}`)))
		answer, err := answers.NextMsgWithContext(testnats.Context(t))
		require.NoError(t, err, "%s asks on %s", asker.login, asker.reply)
		var got struct {
			Message struct{ Data []byte } `json:"message"`
		}
		require.NoError(t, json.Unmarshal(answer.Data, &got))
		require.Equal(t, record, string(got.Message.Data), "%s asks on %s", asker.login, asker.reply)
		require.NoError(t, conn.Flush())
		require.NoError(t, host.Flush())
		count, _, err := seen.Pending()
		require.NoError(t, err)
		require.Equal(t, asker.hears, count, "the answers to %s on %s that the host heard", asker.login, asker.reply)
	}
}
