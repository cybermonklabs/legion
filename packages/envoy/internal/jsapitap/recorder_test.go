package jsapitap_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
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

// TestTheRecorderKeepsEachRequestsReplySubject sends requests with known reply subjects: one
// under the named prefix, one under no prefix, one with no reply at all, and a pull, which stays
// excluded. Requests gives each its reply subject, in the record Subjects reads.
func TestTheRecorderKeepsEachRequestsReplySubject(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	const prefix = "_INBOX.program"
	recorder, err := jsapitap.New(admin, prefix)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, recorder.Close()) })
	require.NoError(t, admin.PublishRequest("$JS.API.INFO", prefix+".one", nil))
	require.NoError(t, admin.PublishRequest("$JS.API.STREAM.NAMES", "elsewhere.two", nil))
	require.NoError(t, admin.Publish("$JS.API.INFO", nil))
	require.NoError(t, admin.PublishRequest("$JS.API.CONSUMER.MSG.NEXT.TAP.reader", prefix+".pull", nil))
	require.NoError(t, recorder.Flush(testwait.Context(t)))
	want := map[string][]jsapitap.Request{
		prefix: {{Subject: "$JS.API.INFO", Reply: prefix + ".one"}},
		jsapitap.Unattributed: {
			{Subject: "$JS.API.STREAM.NAMES", Reply: "elsewhere.two"},
			{Subject: "$JS.API.INFO", Reply: ""},
		},
	}
	require.Equal(t, want, recorder.Requests())
	require.Equal(t, map[string][]string{prefix: {"$JS.API.INFO"}, jsapitap.Unattributed: {"$JS.API.STREAM.NAMES", "$JS.API.INFO"}}, recorder.Subjects())
	snapshot := recorder.Requests()
	snapshot[prefix][0].Reply = "changed"
	require.Equal(t, want, recorder.Requests())
}

// TestAFlushOnAConnectionThatMayPublishNothingRecordsEveryRequestBeforeIt runs the recorder on a
// connection whose user may publish nothing, as a load run's observer may publish nothing under
// $JS.API, and requires Flush to return with every request the server delivered to the recorder
// before it in the record, in the order the program sent them. The connection's one publish,
// which the server refuses, is the control that its user may publish nothing.
func TestAFlushOnAConnectionThatMayPublishNothingRecordsEveryRequestBeforeIt(t *testing.T) {
	t.Parallel()
	seed, user := testnats.User(t)
	uri := testnats.StartNkeyDenied(t, user, ">")
	observer, err := testnats.ConnectSeed(t, uri, seed)
	require.NoError(t, err)
	t.Cleanup(observer.Close)
	const prefix = "_INBOX.program"
	recorder, err := jsapitap.New(observer, prefix)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, recorder.Close()) })
	program, err := nats.Connect(uri)
	require.NoError(t, err)
	t.Cleanup(program.Close)

	ctx := testnats.Context(t)
	want := make([]jsapitap.Request, 100)
	for i := range want {
		want[i] = jsapitap.Request{Subject: "$JS.API.INFO", Reply: fmt.Sprintf("%s.%d", prefix, i)}
		require.NoError(t, program.PublishRequest(want[i].Subject, want[i].Reply, nil))
	}
	require.NoError(t, program.FlushWithContext(ctx))
	require.NoError(t, recorder.Flush(ctx))
	require.Equal(t, map[string][]jsapitap.Request{prefix: want, jsapitap.Unattributed: {}}, recorder.Requests())

	require.NoError(t, observer.Publish("$JS.API.INFO", nil))
	require.NoError(t, observer.FlushWithContext(ctx))
	require.ErrorIs(t, observer.LastError(), nats.ErrPermissionViolation, "the observer's own publish")
}

// TestACanceledFlushDoesNotWaitBehindAnotherFlush holds the recorder's delivery behind a barrier,
// so the first Flush, once the server has answered its ping, still waits for the recorder to
// handle what came before that answer, and requires a Flush whose context is canceled to return
// while that first Flush waits. The connection's writes show when the first Flush sent its ping,
// so the canceled Flush comes after the first one began.
func TestACanceledFlushDoesNotWaitBehindAnotherFlush(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	// A barrier's function runs on whichever asynchronous subscription reaches it last. The
	// recorder's connection makes no request, so it holds no asynchronous reply subscription and
	// the function runs on the recorder's own delivery.
	watch := pingWatch{armed: new(atomic.Bool), pings: make(chan struct{}, 1)}
	conn, err := nats.Connect(uri, nats.SetCustomDialer(watch))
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
	watch.armed.Store(true)
	first := make(chan error, 1)
	go func() { first <- recorder.Flush(t.Context()) }()
	testwait.Receive(t, "the first Flush's ping", watch.pings)
	// The server answers a connection's pings in turn, so once it answers this later one the
	// first Flush has its answer and waits on the held delivery alone.
	ctx := testnats.Context(t)
	require.NoError(t, conn.FlushWithContext(ctx))
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	var canceledErr error
	testwait.Returns(t, "a Flush whose context is canceled, while the first Flush waits for the recorder's delivery", func() {
		canceledErr = recorder.Flush(canceled)
	})
	require.ErrorIs(t, canceledErr, context.Canceled)
	select {
	case err := <-first:
		t.Fatalf("the first Flush returned %v while the recorder's delivery was held", err)
	default:
	}
	releaseDelivery()
	require.NoError(t, testwait.Receive(t, "the first Flush, once the recorder's delivery goes on", first))
}

// pingWatch dials connections that, once armed, report each write holding a ping on pings,
// dropping a report pings has no room for.
type pingWatch struct {
	armed *atomic.Bool
	pings chan struct{}
}

func (w pingWatch) Dial(network, address string) (net.Conn, error) {
	conn, err := net.Dial(network, address)
	if err != nil {
		return nil, err
	}
	return pingWatchedConn{Conn: conn, watch: w}, nil
}

// pingWatchedConn is a connection pingWatch dialed.
type pingWatchedConn struct {
	net.Conn
	watch pingWatch
}

func (c pingWatchedConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if c.watch.armed.Load() && bytes.Contains(b[:n], []byte("PING\r\n")) {
		select {
		case c.watch.pings <- struct{}{}:
		default:
		}
	}
	return n, err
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
