//go:build unix

package testnats

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// natsGoWait is how long nats.go waits for the answer to a JetStream request whose context has no
// deadline (jetstream.go:461 and js.go:303 in v1.55.0), the wait the cleanup's deletes had until
// they waited until the test's deadline.
const natsGoWait = 5 * time.Second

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

// lateJetStream is a server whose JetStream is a client of the test's, as createUnansweredBucket's
// stand-in is (stream_create_test.go): it answers the account information Connect reads at once,
// answers the listing of the account's streams with one stream, LATE, after listAfter, and answers
// the delete of LATE after deleteAfter, each of them never when its delay is noAnswer. listAsked
// receives once the listing has reached it, and deleteAsked once the delete of LATE has. answered,
// when it is not nil, runs once, as the stand-in answers the first account information read, just
// before that answer leaves: Connect waits for that answer, so what answered sets holds by the time
// Connect returns.
func lateJetStream(t *testing.T, listAfter, deleteAfter time.Duration, answered func()) (uri string, listAsked, deleteAsked <-chan struct{}) {
	t.Helper()
	server := start(t, "", nil)
	conn := connectWithoutJetStream(t, server.URL(), "the JetStream stand-in")
	listed := make(chan struct{}, 1)
	deleted := make(chan struct{}, 1)
	asked := func(signal chan<- struct{}) {
		select {
		case signal <- struct{}{}:
		default:
		}
	}
	answer := func(m *natsgo.Msg, after time.Duration, body string) {
		if after == noAnswer {
			return
		}
		time.AfterFunc(after, func() { _ = m.Respond([]byte(body)) })
	}
	var firstInfo sync.Once
	if _, err := conn.Subscribe("$JS.API.>", func(m *natsgo.Msg) {
		switch m.Subject {
		case "$JS.API.INFO":
			if answered != nil {
				firstInfo.Do(answered)
			}
			_ = m.Respond([]byte(`{"type":"io.nats.jetstream.api.v1.account_info_response"}`))
		case "$JS.API.STREAM.NAMES":
			asked(listed)
			answer(m, listAfter, `{"type":"io.nats.jetstream.api.v1.stream_names_response","total":1,"offset":0,"limit":1024,"streams":["LATE"]}`)
		case "$JS.API.STREAM.DELETE.LATE":
			asked(deleted)
			answer(m, deleteAfter, `{"type":"io.nats.jetstream.api.v1.stream_delete_response","success":true}`)
		}
	}); err != nil {
		t.Fatalf("subscribe the JetStream stand-in: %v", err)
	}
	if err := conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the JetStream stand-in: %v", err)
	}
	return server.URL(), listed, deleted
}

// inTime fails t unless a cleanup whose request the server never answered returned by end, the
// recorder's own deadline, and its failure, failure, names the end its wait was given as an
// RFC 3339 time no later than end.
func inTime(t *testing.T, failure string, returned, end time.Time) {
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

// The cleanup waits for the answer to a delete the server sends past nats.go's own wait for a
// JetStream request: at a load near 1,400 on 288 CPUs the shared server answered cmd/listener's
// deletes later than that, and the cleanup failed two tests that had passed. That span is the
// row's subject: the stand-in answers the delete lateDelete, 6 s, after it is asked, a second past
// nats.go's 5 s, and a cleanup that returned sooner than lateDelete did not wait for that answer.
func TestTheCleanupWaitsForADeleteAnsweredPastNatsGosOwnWait(t *testing.T) {
	t.Parallel()
	lateDelete := natsGoWait + time.Second
	uri, _, deleteAsked := lateJetStream(t, 0, lateDelete, nil)
	recorder := &errorRecorder{TB: t}
	begun := time.Now()
	deleteStreams(recorder, uri)
	took := time.Since(begun)
	t.Logf("the cleanup returned %s after it began; the stand-in answers the delete %s after it is asked", took, lateDelete)
	if errs := recorder.recorded(); len(errs) != 0 {
		t.Fatalf("the cleanup of a stream whose delete is answered %s late failed: %q", lateDelete, errs)
	}
	select {
	case <-deleteAsked:
	default:
		t.Fatal("the cleanup never asked the server to delete LATE")
	}
	if took < lateDelete {
		t.Fatalf("the cleanup returned after %s, before the delete's answer %s after it was asked", took, lateDelete)
	}
}

// A delete the server never answers fails the cleanup by name before the test's deadline, so a
// cleanup that waits until that deadline still ends by it. That span is the row's subject: the
// recorder's deadline is 2*window after the stand-in answers Connect's account read, so Connect's
// dial and read run under the test's own deadline, the cleanup's wait ends halfway to the
// recorder's deadline (testDeadline), and the cleanup must have returned by that deadline, its
// failure naming an end no later than it (inTime).
func TestACleanupDeleteTheServerNeverAnswersFailsByNameInTime(t *testing.T) {
	// Not parallel: a wall-clock bound close to what it waits for: the cleanup's wait ends a window
	// after the stand-in's answer, and the row fails when the cleanup returns a window after that,
	// as a test running beside it can make it do.
	const window = time.Second
	recorder := &errorRecorder{TB: t}
	uri, _, deleteAsked := lateJetStream(t, 0, noAnswer, func() { recorder.endIn(2 * window) })
	deleteStreams(recorder, uri)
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
}

// A listing the server never answers fails the cleanup by name before the test's deadline: a
// listing that ended with nothing listed once left every stream of the account in place, and the
// cleanup said nothing. The span is the row's subject, as in
// TestACleanupDeleteTheServerNeverAnswersFailsByNameInTime, and no delete follows the listing.
func TestACleanupListingTheServerNeverAnswersFailsByNameInTime(t *testing.T) {
	// Not parallel: a wall-clock bound close to what it waits for: the cleanup's wait ends a window
	// after the stand-in's answer, and the row fails when the cleanup returns a window after that,
	// as a test running beside it can make it do.
	const window = time.Second
	recorder := &errorRecorder{TB: t}
	uri, listAsked, deleteAsked := lateJetStream(t, noAnswer, 0, func() { recorder.endIn(2 * window) })
	deleteStreams(recorder, uri)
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
	select {
	case <-deleteAsked:
		t.Error("the cleanup asked for a delete with no listing answered")
	default:
	}
	inTime(t, errs[0], returned, end)
}
