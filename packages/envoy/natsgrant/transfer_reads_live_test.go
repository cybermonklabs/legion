//go:build unix

package natsgrant_test

import (
	"encoding/json"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// TestAHostReachesNoAddressOfARecordOfAMove: the server's answers to a listener, to Dispatch, to the listener beside it
// and to an edge listener about a record reach no subscription that a host may make. The read that asks on the ordinary inbox shows what a host hears there.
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
		"host": natsgrant.Host(machine), "listener": natsgrant.Listener(machine, storeWords), "dispatch": natsgrant.Dispatch(machine, storeWords),
		"dispatch-listener": natsgrant.DispatchListener(machine, storeWords), "edge": edgeGrant,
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

	const key = "$KV." + native.TransfersBucket + "."
	reads := []struct{ what, subject, body string }{
		{"one record", "$JS.API.STREAM.MSG.GET." + stream, `{"last_by_subj":"` + key + `ses_a"}`},
		{"the keys of a scan", "$JS.API.STREAM.INFO." + stream, `{"subjects_filter":"` + key + `>"}`},
		{"the next record of a scan", "$JS.API.STREAM.MSG.GET." + stream, `{"seq":1,"next_by_subj":"` + key + `>"}`},
	}
	for _, asker := range []struct {
		login, reply string
		hears        int
	}{
		{"listener", known, 0},
		{"dispatch", known, 0},
		{"dispatch-listener", known, 0},
		{"edge", natsgrant.EdgeInboxPrefix(machine) + ".known", 0},
		{"listener", "_INBOX.known", len(reads)},
	} {
		conn, _ := streamNamesConnection(t, server.URL(), seeds[asker.login], asker.login)
		answers, err := conn.SubscribeSync(asker.reply)
		require.NoError(t, err)
		for _, read := range reads {
			require.NoError(t, conn.PublishRequest(read.subject, asker.reply, []byte(read.body)))
			answer, err := answers.NextMsgWithContext(testnats.Context(t))
			require.NoError(t, err, "%s asks for %s on %s", asker.login, read.what, asker.reply)
			var got struct {
				Message struct {
					Subject string `json:"subject"`
					Data    []byte `json:"data"`
				} `json:"message"`
				State struct {
					Subjects map[string]uint64 `json:"subjects"`
				} `json:"state"`
			}
			require.NoError(t, json.Unmarshal(answer.Data, &got))
			if got.Message.Subject == "" {
				require.Equal(t, map[string]uint64{key + "ses_a": 1}, got.State.Subjects, "%s asks for %s: %s", asker.login, read.what, answer.Data)
				continue
			}
			require.Equal(t, record, string(got.Message.Data), "%s asks for %s", asker.login, read.what)
		}
		require.NoError(t, conn.Flush())
		require.NoError(t, host.Flush())
		count, _, err := seen.Pending()
		require.NoError(t, err)
		require.Equal(t, asker.hears, count, "the answers to %s on %s that the host heard", asker.login, asker.reply)
	}
}
