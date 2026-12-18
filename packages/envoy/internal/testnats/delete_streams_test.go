//go:build unix

package testnats

import (
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// errorRecorder is t with each Errorf recorded rather than failing t. Its deadline is t's.
type errorRecorder struct {
	testing.TB

	mu     sync.Mutex
	errors []string
}

func (r *errorRecorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *errorRecorder) Deadline() (time.Time, bool) {
	if timed, ok := r.TB.(interface{ Deadline() (time.Time, bool) }); ok {
		return timed.Deadline()
	}
	return time.Time{}, false
}

func (r *errorRecorder) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.errors...)
}

// noAnswer is an answer's delay that holds the answer for good.
const noAnswer = time.Duration(-1)

// pipeCore creates a core NATS server and clients on its in-process net.Pipe
// transport, all inside the caller's bubble. Clients close before the server.
//
// Only context-bearing requests and flushes are safe here. nats.go v1.55.0's
// newRequest, NextMsg and FlushTimeout use a process-wide timer pool that can share
// a timer across bubbles. FlushWithContext, RequestWithContext and the JetStream
// API avoid that pool, as do Publish, Respond and Close. The same constraint keeps
// live NATS out of synctest in cmd/listener/publish_refusal_exception_test.go.
func pipeCore(t testing.TB) func() *natsgo.Conn {
	t.Helper()
	server, err := natsserver.NewServer(&natsserver.Options{
		DontListen: true,
		NoSigs:     true,
		NoLog:      true,
	})
	if err != nil {
		t.Fatalf("create the pipe-backed NATS server: %v", err)
	}
	server.Start()
	t.Cleanup(func() {
		server.Shutdown()
		server.WaitForShutdown()
		synctest.Wait()
	})
	return func() *natsgo.Conn {
		conn, err := natsgo.Connect(natsgo.DefaultURL,
			natsgo.InProcessServer(server), natsgo.NoReconnect(),
			natsgo.Timeout(left(t)))
		if err != nil {
			t.Fatalf("connect to the pipe-backed NATS server: %v", err)
		}
		t.Cleanup(conn.Close)
		return conn
	}
}

type delayedReplies struct {
	t testing.TB

	mu       sync.Mutex
	stopping bool
	timers   []*time.Timer
	pending  sync.WaitGroup
}

func signalCleanupRequest(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (r *delayedReplies) respond(m *natsgo.Msg, body string, answered chan<- struct{}) {
	if err := m.Respond([]byte(body)); err != nil {
		r.mu.Lock()
		stopping := r.stopping
		r.mu.Unlock()
		if !stopping {
			r.t.Errorf("the JetStream stand-in could not answer %s: %v", m.Subject, err)
		}
		return
	}
	if answered != nil {
		signalCleanupRequest(answered)
	}
}

func (r *delayedReplies) answer(m *natsgo.Msg, after time.Duration, body string, answered chan<- struct{}) {
	if after == noAnswer {
		return
	}
	if after == 0 {
		r.respond(m, body, answered)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopping {
		return
	}
	r.pending.Add(1)
	timer := time.AfterFunc(after, func() {
		defer r.pending.Done()
		r.respond(m, body, answered)
	})
	r.timers = append(r.timers, timer)
}

// close stops pending timers and joins running replies. lateJetStream registers it just after
// pipeCore registers the stand-in's Close, so the cleanups, run last first, join the replies and
// then close the stand-in at once.
func (r *delayedReplies) close() {
	r.mu.Lock()
	r.stopping = true
	for _, timer := range r.timers {
		if timer.Stop() {
			r.pending.Done()
		}
	}
	r.mu.Unlock()
	r.pending.Wait()
}

// lateJetStream serves JetStream API replies on a core NATS server inside the
// caller's bubble, as createUnansweredBucket's stand-in does on a real socket.
// It answers account information at once, lists LATE after listAfter, and answers
// its delete after deleteAfter; noAnswer withholds the corresponding reply.
// listAsked and deleteAsked signal their requests, and deleteAnswered signals a
// successful delete reply. answered runs once just before the first account
// reply, so what it sets holds before the returned client's readiness read ends.
func lateJetStream(t testing.TB, listAfter, deleteAfter time.Duration, answered func()) (client *natsgo.Conn, listAsked, deleteAsked, deleteAnswered <-chan struct{}) {
	t.Helper()
	open := pipeCore(t)
	standIn := open()
	replies := &delayedReplies{t: t}
	t.Cleanup(replies.close)
	listed := make(chan struct{}, 1)
	deleted := make(chan struct{}, 1)
	answeredDelete := make(chan struct{}, 1)
	var firstInfo sync.Once
	if _, err := standIn.Subscribe("$JS.API.>", func(m *natsgo.Msg) {
		switch m.Subject {
		case "$JS.API.INFO":
			if answered != nil {
				firstInfo.Do(answered)
			}
			replies.answer(m, 0, `{"type":"io.nats.jetstream.api.v1.account_info_response"}`, nil)
		case "$JS.API.STREAM.NAMES":
			signalCleanupRequest(listed)
			replies.answer(m, listAfter, `{"type":"io.nats.jetstream.api.v1.stream_names_response","total":1,"offset":0,"limit":1024,"streams":["LATE"]}`, nil)
		case "$JS.API.STREAM.DELETE.LATE":
			signalCleanupRequest(deleted)
			replies.answer(m, deleteAfter, `{"type":"io.nats.jetstream.api.v1.stream_delete_response","success":true}`, answeredDelete)
		}
	}); err != nil {
		t.Fatalf("subscribe the JetStream stand-in: %v", err)
	}
	if err := standIn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the JetStream stand-in: %v", err)
	}
	client = open()
	ready, err := client.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream for the cleanup connection's readiness: %v", err)
	}
	if _, err := ready.AccountInfo(natsgo.Context(Context(t))); err != nil {
		t.Fatalf("read the cleanup connection's JetStream account information: %v", err)
	}
	return client, listed, deleted, answeredDelete
}

// The cleanup waits for a delete answer that arrives after nats.go's own
// five-second JetStream request wait. The stand-in answers six seconds after the
// delete reaches it. That span is the row's subject: a cleanup that returns sooner
// did not wait for the delayed answer.
// The stand-in's delay and the cleanup's elapsed time use the bubble's clock.
func TestTheCleanupWaitsForADeleteAnsweredPastNatsGosOwnWait(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		lateDelete := natsDefaultWait + time.Second
		conn, _, deleteAsked, deleteAnswered := lateJetStream(t, 0, lateDelete, nil)
		recorder := &errorRecorder{TB: t}
		begun := time.Now()
		deleteStreamsOn(recorder, conn)
		took := time.Since(begun)
		t.Logf("the cleanup returned %s after it began; the stand-in answers the delete %s after it is asked", took, lateDelete)
		select {
		case <-deleteAsked:
		default:
			t.Fatal("the cleanup never asked the server to delete LATE")
		}
		if errs := recorder.recorded(); len(errs) != 0 {
			t.Fatalf("the cleanup of a stream whose delete is answered %s late failed: %q", lateDelete, errs)
		}
		if took < lateDelete {
			t.Fatalf("the cleanup returned after %s, before the delete's answer %s after it was asked", took, lateDelete)
		}
		synctest.Wait()
		select {
		case <-deleteAnswered:
		default:
			t.Fatal("the cleanup returned without the stand-in sending the delete's answer")
		}
	})
}
