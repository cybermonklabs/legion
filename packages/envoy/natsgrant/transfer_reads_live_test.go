//go:build unix

package natsgrant_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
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

// TestEachListenerReadsTheRecordsOfMoves: control: remove TransferReads from Listener.
func TestEachListenerReadsTheRecordsOfMoves(t *testing.T) {
	t.Parallel()
	const (
		machine = "reads-records"
		stream  = "KV_" + native.TransfersBucket
		key     = "$KV." + native.TransfersBucket + ".ses_a"
	)
	edge, err := natsgrant.Edge(machine, []string{"ACME"})
	require.NoError(t, err)
	rows := []struct {
		name    string
		grant   natsgrant.Permissions
		reads   func(*bus.Client) bus.JetStreamAPI
		options []bus.ConnectOption
		refused bool
	}{
		{name: "listener", grant: natsgrant.Listener(machine, storeWords), reads: bus.TransferReads},
		{name: "listener host", grant: natsgrant.ListenerHost(machine, storeWords), reads: bus.TransferReads},
		{name: "edge", grant: edge, reads: bus.TransferReadsOnOwnInbox, options: []bus.ConnectOption{
			bus.WithInboxPrefix(natsgrant.EdgeInboxPrefix(machine)), bus.WithStreamMessageReads(),
		}},
		{name: "host", grant: natsgrant.Host(machine), reads: bus.TransferReadsOnOwnInbox, refused: true},
	}
	seeds := make([]string, len(rows))
	users := make([]testnats.GrantedUser, len(rows))
	for i, row := range rows {
		seed, public := testnats.User(t)
		seeds[i], users[i] = seed, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(row.grant)}
	}
	server := testnats.StartGranted(t, users...)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	records, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: native.TransfersBucket, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	before := time.Now()
	_, err = records.Put("ses_a", []byte("one"))
	require.NoError(t, err)
	seq, err := records.Put("ses_a", []byte("two"))
	require.NoError(t, err)
	for i, row := range rows {
		client, err := bus.Connect([]string{server.URL()}, append([]bus.ConnectOption{
			bus.WithName(row.name), bus.WithEnvironment(testnats.SeedOnly(seeds[i])),
		}, row.options...)...)
		require.NoError(t, err)
		t.Cleanup(client.Close)
		ctx, api := testnats.Context(t), row.reads(client)
		last, err := bus.LastValue(ctx, api, stream, key, "test")
		if row.refused {
			require.ErrorIs(t, err, bus.ErrPublishDenied, row.name)
			continue
		}
		require.NoError(t, err, row.name)
		require.Equal(t, "two", string(last.Data), row.name)
		require.WithinRange(t, last.StoredAt, before.Add(-time.Second), time.Now().Add(time.Second), row.name)
		next, err := bus.NextValue(ctx, api, stream, "$KV."+native.TransfersBucket+".>", 1)
		require.NoError(t, err, row.name)
		require.Equal(t, last, next, row.name)
		listed, err := bus.ListSubjects(ctx, api, stream, "$KV."+native.TransfersBucket+".>")
		require.NoError(t, err, row.name)
		require.Equal(t, []string{key}, listed, row.name)
		summary, err := bus.ReadStreamSummary(ctx, api, stream)
		require.True(t, errors.Is(err, bus.ErrNoStreamID), "%s: a bucket without an identity gave %v", row.name, err)
		require.Equal(t, seq, summary.LastSeq, row.name)
	}
}

func TestTheSharedLoginHearsNoReadOfARecordOfAMove(t *testing.T) {
	t.Parallel()
	const (
		machine = "reads-records"
		stream  = "KV_" + native.TransfersBucket
		keys    = "$KV." + native.TransfersBucket + "."
	)
	edge, err := natsgrant.Edge(machine, []string{"ACME"})
	require.NoError(t, err)
	shared := natsgrant.Host(machine)
	listeners := []struct {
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
	}
	hostSeed, hostKey := testnats.User(t)
	users, seeds := []testnats.GrantedUser{{Public: hostKey, Grant: streamNamesServerGrant(shared)}}, make([]string, len(listeners))
	for i, listener := range listeners {
		seed, public := testnats.User(t)
		seeds[i], users = seed, append(users, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(listener.grant)})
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
	for i, listener := range listeners {
		client, err := bus.Connect([]string{server.URL()}, append([]bus.ConnectOption{
			bus.WithName(listener.name), bus.WithEnvironment(testnats.SeedOnly(seeds[i])),
		}, listener.options...)...)
		require.NoError(t, err)
		t.Cleanup(client.Close)
		hears(client.Conn)
		ctx, api := testnats.Context(t), listener.reads(client)
		_, err = bus.LastValue(ctx, api, stream, keys+"ses_a", "test")
		require.NoError(t, err, listener.name)
		_, err = bus.NextValue(ctx, api, stream, keys+">", 1)
		require.NoError(t, err, listener.name)
		_, err = bus.ListSubjects(ctx, api, stream, keys+">")
		require.NoError(t, err, listener.name)
		_, err = bus.ReadStreamSummary(ctx, api, stream)
		require.ErrorIs(t, err, bus.ErrNoStreamID, listener.name)
		require.Empty(t, hears(client.Conn), "what the shared login heard while the %s read", listener.name)
	}
	_, err = admin.RequestWithContext(testnats.Context(t), "$JS.API.STREAM.INFO."+stream, nil)
	require.NoError(t, err)
	require.NotEmpty(t, hears(admin), "a read on the ordinary inbox reaches the shared login, so it listens")
}
