package testnats

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/jsapitap"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheRecorderGivesEachJetStreamRequestToItsProgram(t *testing.T) {
	t.Parallel()
	_, uri := Start(t)
	admin := Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: "TAP", Subjects: []string{"tap"}})
	require.NoError(t, err)
	_, err = js.AddConsumer("TAP", &nats.ConsumerConfig{Durable: "reader", AckPolicy: nats.AckExplicitPolicy})
	require.NoError(t, err)
	recorder := RecordJSAPI(t, uri, "_INBOX.one", "_INBOX.two")
	// An answered request is not yet one the recorder's connection has: the server hands a request
	// to its subscriptions one after another on the read goroutine of the connection that sent it,
	// JetStream's API subscription and the recorder's in an order of its own, and JetStream answers
	// on goroutines of its own. The server answers a connection's ping only once that goroutine has
	// handled everything sent before it, so each connection that sends requests, the admin's among
	// them, flushes after its last one (jsapitap.Recorder.Flush: "flush those connections first").
	for prefix, count := range map[string]int{"_INBOX.one": 2, "_INBOX.two": 4} {
		conn, err := nats.Connect(uri, nats.CustomInboxPrefix(prefix))
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		for range count {
			_, err := conn.RequestWithContext(testwait.Context(t), "$JS.API.INFO", nil)
			require.NoError(t, err)
		}
		require.NoError(t, conn.FlushWithContext(Context(t)))
	}
	pull, err := admin.RequestWithContext(testwait.Context(t), "$JS.API.CONSUMER.MSG.NEXT.TAP.reader", []byte(`{"batch":1,"no_wait":true}`))
	require.NoError(t, err)
	require.Equal(t, "404", pull.Header.Get("Status"))
	_, err = admin.RequestWithContext(testwait.Context(t), "$JS.API.INFO", nil)
	require.NoError(t, err)
	require.NoError(t, admin.FlushWithContext(Context(t)))
	require.NoError(t, recorder.Flush(testwait.Context(t)))
	require.Equal(t, map[string]int{"_INBOX.one": 2, "_INBOX.two": 4, jsapitap.Unattributed: 1}, recorder.Counts())
	require.Equal(t, map[string][]string{
		"_INBOX.one":          {"$JS.API.INFO", "$JS.API.INFO"},
		"_INBOX.two":          {"$JS.API.INFO", "$JS.API.INFO", "$JS.API.INFO", "$JS.API.INFO"},
		jsapitap.Unattributed: {"$JS.API.INFO"},
	}, recorder.Subjects())
}
