package jsapitap_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/jsapitap"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheRecorderGivesEachJetStreamRequestToItsProgram(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: "TAP", Subjects: []string{"tap"}})
	require.NoError(t, err)
	_, err = js.AddConsumer("TAP", &nats.ConsumerConfig{Durable: "reader", AckPolicy: nats.AckExplicitPolicy})
	require.NoError(t, err)

	const first, second = "_INBOX.program", "_INBOX.program.worker"
	recorder, err := jsapitap.New(admin, first, second)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, recorder.Close()) })

	// An answered request is not yet one the recorder's connection has: the server hands a request
	// to its subscriptions one after another on the read goroutine of the connection that sent it,
	// JetStream's API subscription and the recorder's in an order of its own, and JetStream answers
	// on goroutines of its own, so a program can hold its answer before the request is queued for
	// the recorder. The server answers a connection's ping only once that goroutine has handled
	// everything sent before it, so each program flushes its connection after its last request
	// (Recorder.Flush: "flush those connections first"). The requests below go out on the
	// recorder's own connection, ahead of its Flush, and need no flush of their own.
	ctx := testnats.Context(t)
	var programs sync.WaitGroup
	for _, row := range []struct {
		prefix string
		count  int
	}{{first, 3}, {second, 5}} {
		conn, err := nats.Connect(uri, nats.CustomInboxPrefix(row.prefix))
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		programs.Go(func() {
			for range row.count {
				answer, err := conn.RequestWithContext(testwait.Context(t), "$JS.API.INFO", nil)
				if !assertAccountInfo(t, answer, err) {
					return
				}
				_ = recorder.Counts()
				_ = recorder.Subjects()
			}
			if err := conn.FlushWithContext(ctx); err != nil {
				t.Errorf("flush %s's connection after its requests: %v", row.prefix, err)
			}
		})
	}
	programs.Wait()
	pull, err := admin.RequestWithContext(testwait.Context(t), "$JS.API.CONSUMER.MSG.NEXT.TAP.reader", []byte(`{"batch":1,"no_wait":true}`))
	require.NoError(t, err)
	require.Equal(t, "404", pull.Header.Get("Status"))
	answer, err := admin.RequestWithContext(testwait.Context(t), "$JS.API.INFO", nil)
	require.True(t, assertAccountInfo(t, answer, err))
	require.NoError(t, recorder.Flush(testwait.Context(t)))
	require.Equal(t, map[string]int{first: 3, second: 5, jsapitap.Unattributed: 1}, recorder.Counts())
	want := map[string][]string{first: {}, second: {}, jsapitap.Unattributed: {"$JS.API.INFO"}}
	for range 3 {
		want[first] = append(want[first], "$JS.API.INFO")
	}
	for range 5 {
		want[second] = append(want[second], "$JS.API.INFO")
	}
	require.Equal(t, want, recorder.Subjects())
	snapshot := recorder.Subjects()
	snapshot[first][0] = "changed"
	require.Equal(t, want, recorder.Subjects())
}

// TestACanceledFlushDoesNotWaitBehindAnotherFlush holds the recorder's delivery behind a barrier,
// so the first Flush's sentinel cannot reach the recorder, and requires a Flush whose context is
// canceled to return while that first Flush still waits for its sentinel.
func TestACanceledFlushDoesNotWaitBehindAnotherFlush(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	observer := testnats.Connect(t, uri)
	t.Cleanup(observer.Close)
	sentinels, err := observer.SubscribeSync("$JS.API._TAP.>")
	require.NoError(t, err)
	require.NoError(t, observer.Flush())
	// testnats.Connect's requests leave an asynchronous reply subscription on its connection, and a
	// barrier's function runs on whichever asynchronous subscription reaches it last. The recorder's
	// connection makes no request, so the function runs on the recorder's own delivery.
	conn, err := nats.Connect(uri)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	recorder, err := jsapitap.New(conn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, recorder.Close()) })
	release := make(chan struct{})
	releaseDelivery := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseDelivery)
	require.NoError(t, conn.Barrier(func() { <-release }))

	// The first Flush's context ends with the test, after the shared wait's give-up, so a Flush
	// queued behind it fails the wait below rather than returning when that context ends.
	first := make(chan error, 1)
	go func() { first <- recorder.Flush(t.Context()) }()
	ctx := testwait.Context(t)
	_, err = sentinels.NextMsgWithContext(ctx)
	require.NoError(t, err, "the first Flush's sentinel")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	var canceledErr error
	testwait.Returns(t, "a Flush whose context is canceled, while the first Flush waits for its sentinel", func() {
		canceledErr = recorder.Flush(canceled)
	})
	require.ErrorIs(t, canceledErr, context.Canceled)
	releaseDelivery()
	require.NoError(t, testwait.Receive(t, "the first Flush, once the recorder's delivery goes on", first))
}

func assertAccountInfo(t *testing.T, answer *nats.Msg, err error) bool {
	t.Helper()
	if err != nil {
		t.Errorf("request account info: %v", err)
		return false
	}
	var body struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(answer.Data, &body); err != nil || body.Type != "io.nats.jetstream.api.v1.account_info_response" {
		t.Errorf("account info answer %s: %v", answer.Data, err)
		return false
	}
	return true
}
