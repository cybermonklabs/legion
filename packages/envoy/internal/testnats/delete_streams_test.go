//go:build unix

package testnats

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// errorRecorder is t with each Errorf recorded rather than failing t, and with a deadline of its
// own, end, once endIn has set it: a wait that begins then ends halfway to end (testDeadline), as
// one of a test run with a short -timeout does. Until then its deadline is t's.
type errorRecorder struct {
	testing.TB

	mu     sync.Mutex
	end    time.Time
	errors []string
}

func (r *errorRecorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// endIn sets the recorder's own deadline d from now, the first time it is called.
func (r *errorRecorder) endIn(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.end.IsZero() {
		r.end = time.Now().Add(d)
	}
}

// ownEnd is the deadline endIn set, or the zero time before it has.
func (r *errorRecorder) ownEnd() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.end
}

func (r *errorRecorder) Deadline() (time.Time, bool) {
	if end := r.ownEnd(); !end.IsZero() {
		return end, true
	}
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
	// The late answer against the cleanup's bound is the row's subject. Every caller runs the
	// stand-in inside testwait.Bubble, so after passes on the bubble's clock.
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

// inTime fails t unless a cleanup whose request the server never answered returned by end, the
// recorder's own deadline, and its failure, failure, names the end its wait was given as an
// RFC 3339 time no later than end.
func inTime(t testing.TB, failure string, returned, end time.Time) {
	t.Helper()
	if returned.After(end) {
		t.Errorf("the cleanup returned at %s, past the test's deadline %s", returned.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano))
	}
	_, named, _ := strings.Cut(failure, "no answer by ")
	named, _, _ = strings.Cut(named, ", short of the test's deadline")
	waited, err := time.Parse(time.RFC3339, named)
	if err != nil {
		t.Errorf("the cleanup's failure %q names its end as %q, not as an RFC 3339 time: %v", failure, named, err)
		return
	}
	if waited.After(end) {
		t.Errorf("the cleanup's failure names the end %s, past the test's deadline %s", named, end.Format(time.RFC3339Nano))
	}
}

// The cleanup deletes every stream of the test's account on a real server, and says nothing.
func TestTheCleanupDeletesEveryStreamOfTheTestsAccount(t *testing.T) {
	t.Parallel()
	uri := URL(t)
	conn := Connect(t, uri)
	defer conn.Close()
	js, err := jetstream.New(conn, RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "PLAIN", Subjects: []string{"plain.>"}}); err != nil {
		t.Fatalf("create stream PLAIN: %v", err)
	}
	if _, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: "bucket"}); err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	recorder := &errorRecorder{TB: t}
	deleteStreams(recorder, uri)
	if errs := recorder.recorded(); len(errs) != 0 {
		t.Fatalf("the cleanup failed: %q", errs)
	}
	names := js.StreamNames(ctx)
	var left []string
	for name := range names.Name() {
		left = append(left, name)
	}
	if err := names.Err(); err != nil {
		t.Fatalf("list the streams the cleanup left: %v", err)
	}
	if len(left) != 0 {
		t.Fatalf("the cleanup left streams %q", left)
	}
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

// A delete the server never answers fails the cleanup by name before the test's
// deadline. The recorder's deadline is 2*window after the stand-in answers the
// client's readiness account read. The cleanup's wait ends halfway to that
// deadline (testDeadline); its actual return and the end named in its failure
// must both be no later than that deadline (inTime), all on the bubble's clock.
func TestACleanupDeleteTheServerNeverAnswersFailsByNameInTime(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		const window = time.Second
		recorder := &errorRecorder{TB: t}
		conn, _, deleteAsked, _ := lateJetStream(t, 0, noAnswer, func() { recorder.endIn(2 * window) })
		deleteStreamsOn(recorder, conn)
		returned := time.Now()
		end := recorder.ownEnd()
		errs := recorder.recorded()
		t.Logf("the cleanup returned at %s, with the test's deadline at %s: %q", returned.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), errs)
		select {
		case <-deleteAsked:
		default:
			t.Fatalf("the cleanup never asked the server to delete LATE: %q", errs)
		}
		if len(errs) != 1 || !strings.Contains(errs[0], "delete the test's stream LATE: no answer by ") || !strings.Contains(errs[0], "short of the test's deadline") {
			t.Fatalf("a cleanup whose delete is never answered failed with %q, want one failure naming the stream and the test's deadline", errs)
		}
		inTime(t, errs[0], returned, end)
	})
}

// An unanswered listing fails the cleanup by name before the test's deadline.
// An empty name channel does not prove that the listing succeeded, so the cleanup
// also checks the iterator's error. No delete follows an unanswered listing.
// As in TestACleanupDeleteTheServerNeverAnswersFailsByNameInTime, the row checks
// both the cleanup's return and the end named in its failure, on the bubble's clock.
func TestACleanupListingTheServerNeverAnswersFailsByNameInTime(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		const window = time.Second
		recorder := &errorRecorder{TB: t}
		conn, listAsked, deleteAsked, _ := lateJetStream(t, noAnswer, 0, func() { recorder.endIn(2 * window) })
		deleteStreamsOn(recorder, conn)
		returned := time.Now()
		end := recorder.ownEnd()
		errs := recorder.recorded()
		t.Logf("the cleanup returned at %s, with the test's deadline at %s: %q", returned.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano), errs)
		select {
		case <-listAsked:
		default:
			t.Fatalf("the cleanup never asked the server for the account's streams: %q", errs)
		}
		if len(errs) != 1 || !strings.Contains(errs[0], "list the test's streams to delete them: no answer by ") || !strings.Contains(errs[0], "short of the test's deadline") {
			t.Fatalf("a cleanup whose listing is never answered failed with %q, want one failure naming the listing and the test's deadline", errs)
		}
		synctest.Wait()
		select {
		case <-deleteAsked:
			t.Error("the cleanup asked for a delete with no listing answered")
		default:
		}
		inTime(t, errs[0], returned, end)
	})
}

// failedConnectRecorder ends only the attempted Connect's goroutine on Fatalf.
// Its deadline leaves the child's shared waits time to observe the server's close.
type failedConnectRecorder struct {
	*errorRecorder
}

func (r *failedConnectRecorder) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	runtime.Goexit()
}

func (r *failedConnectRecorder) Deadline() (time.Time, bool) {
	return testwait.GiveUpAt(r.TB)
}

// failedConnectChildGuard is the -timeout of the failed Connect's child (testwait.RunChild), and
// it sets the child's two ends on the wall clock. The child's own waits, its observer of the
// server's open-client count among them, give up 30 s before it (testwait.GiveUpAt), about 90 s
// into the child. The recorder hands Connect that moment as its deadline, so Connect's dial and
// JetStream readiness wait end startMargin before it (testDeadline), about 60 s in, and the
// observer still has about 30 s to see the server drop the connection the failed Connect opened.
// The child takes no testwait.SetUpDone: that would stand every wait of the binary at its give-up,
// so the readiness wait and the observer would share one end, and the observer would read the
// server's count once rather than wait while the server handles the closed socket.
const failedConnectChildGuard = 2 * time.Minute

// A core connection whose JetStream readiness fails closes before ownership can
// reach the caller. The child keeps the real socket and readiness clocks, with a
// separate, later deadline for observing the server's open-client count.
func TestAConnectWhoseJetStreamNeverAnswersClosesItsConnection(t *testing.T) {
	t.Parallel()
	const marker = "ENVOY_TEST_CONNECT_WITHOUT_JETSTREAM_CHILD"
	if os.Getenv(marker) != "1" {
		stdout, stderr, err := testwait.RunChild(t, os.Args[0], failedConnectChildGuard,
			"^TestAConnectWhoseJetStreamNeverAnswersClosesItsConnection$", marker+"=1")
		if err != nil || !strings.Contains(stdout, "--- PASS: TestAConnectWhoseJetStreamNeverAnswersClosesItsConnection (") {
			t.Fatalf("the failed Connect's connection-close child did not pass: %v\n%s\nstderr:\n%s", err, stdout, stderr)
		}
		t.Logf("the connection-close child passed:\n%s\nstderr:\n%s", stdout, stderr)
		return
	}

	server, err := natsserver.NewServer(&natsserver.Options{
		Host:   testport.LoopbackIP().String(),
		Port:   -1,
		NoSigs: true,
		NoLog:  true,
	})
	if err != nil {
		t.Fatalf("create the core NATS server: %v", err)
	}
	started := make(chan struct{})
	t.Cleanup(func() {
		server.Shutdown()
		server.WaitForShutdown()
		<-started
	})
	go func() {
		defer close(started)
		server.Start()
	}()
	testwait.Until(t, "the core NATS server to listen", func() (bool, bool) {
		listening := server.Addr() != nil
		return listening, listening
	})

	recorder := &failedConnectRecorder{errorRecorder: &errorRecorder{TB: t}}
	testwait.Returns(t, "Connect to end after its JetStream readiness fails", func() {
		Connect(recorder, server.ClientURL()).Close()
	})
	if errs := recorder.recorded(); len(errs) != 1 || !strings.Contains(errs[0], "JetStream to answer an operation") {
		t.Fatalf("Connect without JetStream recorded %q, want one JetStream-readiness failure", errs)
	}
	stats, err := server.Varz(nil)
	if err != nil {
		t.Fatalf("read the core NATS server's connection totals: %v", err)
	}
	if stats.TotalConnections == 0 {
		t.Fatal("the core NATS server never took the attempted Connect's connection")
	}
	testwait.Until(t, "the server still holds the connection the failed Connect opened", func() (int, bool) {
		open := server.NumClients()
		return open, open == 0
	})
}
