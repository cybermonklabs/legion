package session

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func knownBucketGrant() []string {
	stream := "KV_" + bus.KnownSessionBucket
	return []string{
		"$JS.API.INFO",
		"$JS.API.STREAM.INFO." + stream,
		"$JS.API.STREAM.CREATE." + stream,
		"$JS.API.DIRECT.GET." + stream + ".>",
		"$JS.API.STREAM.MSG.GET." + stream,
		"$KV." + bus.KnownSessionBucket + ".>",
		"$JS.API.CONSUMER.CREATE." + stream + ".>",
		"$JS.API.CONSUMER.DELETE." + stream + ".>",
		"$JS.FC." + stream + ".>",
	}
}

// If this test fails because it is brittle, delete it.
func TestAKnownBucketOpenWhileNATSReconnectsFailsByName(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	client, err := bus.Connect([]string{uri}, append(givenUpWallOptions(t), bus.WithName(t.Name()))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	srv.Stop(t)
	testwait.Until(t, "the connection to read RECONNECTING after its server stopped", func() (nats.Status, bool) {
		status := client.Conn.Status()
		return status, status == nats.RECONNECTING
	})

	opening, err := knownJetStream(client.Conn, knownBucketOpenWait)
	if err != nil {
		t.Fatalf("build the open's JetStream context: %v", err)
	}
	if _, err := openKnownBucket(context.Background(), client.Conn, 1, opening, knownBucketServeWait); !errors.Is(err, bus.ErrReconnecting) {
		t.Fatalf("the open while NATS reconnects failed with %v, want bus.ErrReconnecting", err)
	}

	logs := &lockedWriter{}
	known, err := OpenKnownSessions(t.Context(), client.Conn, append(givenUpKnownOptions(t),
		WithKnownSessionReplicas(1),
		WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))),
		withKnownSessionRetry(time.Hour, time.Hour))...)
	if err != nil {
		t.Fatalf("open the store while NATS reconnects: %v", err)
	}
	t.Cleanup(known.StopWatch)
	if warned := logs.Lines("the known-session bucket is not open"); !strings.Contains(warned, "bus: NATS is reconnecting") {
		t.Fatalf("the start's WARN reads %q, want it to name the reconnect: bus: NATS is reconnecting", warned)
	}
}

// A store whose NATS user may not open the bucket opens all the same, within one attempt's wait:
// it stops no start, waits for no cache, answers no record and writes nothing, and says so once.
// When the grant arrives an attempt of its own opens the bucket, with no restart, and the store
// writes and reads from then on. The grant names none of the bucket's subjects. The test uses a
// raw NATS connection, so the denied request times out instead of returning a permission refusal
// immediately as a bus client's connection would.
//
// That the open returns within one attempt's wait is two facts, both read on a store of the row's
// own whose retry is an hour away. That the open made one attempt is read from the lookups the
// server refused that store: the store below retries every 100 ms, and its retry's lookups would
// race the count. The store's one log line is no count either, since a start writes it once however
// many attempts it makes. That the attempt waits knownBucketOpenWait, and not nats.go's own five
// seconds or the serve wait, is read twice: from the open wait the store was opened with, and from
// the wait the attempt's own JetStream context carries (knownJetStream), which the store hands the
// row before the attempt sends anything through it (withKnownSessionOpenings) and which must be
// that open wait, so an attempt whose context does not carry it fails the row. That wait is this
// row's subject, so the store is opened with no wait of the test's.
// If this test fails because it is brittle, delete it.
func TestAKnownSessionStoreOpensItsDeniedBucketOnceTheGrantArrives(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "nothing.this.store.uses")

	refused := &refusals{}
	counting, err := testnats.ConnectSeed(t, grant.URL, seed, nats.ErrorHandler(refused.handle))
	if err != nil {
		t.Fatalf("connect as the user whose grant does not carry the bucket: %v", err)
	}
	t.Cleanup(counting.Close)
	// The open runs on its own goroutine, so the row can start the bounding request once the server
	// has refused the open's lookup: the open's wait began when it sent that lookup, before the
	// refusal, so the bound starts no earlier than the open's own wait.
	type opened struct {
		known *KnownSessions
		err   error
	}
	open := make(chan opened, 1)
	openings := make(chan nats.JetStreamContext, 1)
	go func() {
		known, err := OpenKnownSessions(t.Context(), counting,
			WithKnownSessionReplicas(1),
			WithKnownSessionLogger(slog.New(slog.NewTextHandler(&lockedWriter{}, nil))),
			withKnownSessionRetry(time.Hour, time.Hour),
			withKnownSessionOpenings(func(opening nats.JetStreamContext) {
				select {
				case openings <- opening:
				default:
				}
			}))
		open <- opened{known, err}
	}()
	waitFor(t, "the server to refuse the open's lookup", refused.refusedLookup)
	// The bounding request goes to a subject the user may not publish to: the server drops it as
	// it drops the open's lookup, so nothing answers it and it waits until its deadline, where a
	// request to a subject nobody serves is answered at once (no responders). Its span, twice
	// knownBucketOpenWait, is the row's subject (the bound one attempt of the open may take), not a
	// wait for a fact, so it stays a span of real time.
	bound, endBound := context.WithTimeout(context.Background(), 2*knownBucketOpenWait)
	defer endBound()
	bounding := make(chan error, 1)
	go func() {
		_, err := counting.RequestWithContext(bound, "session.test.open-bound", nil)
		bounding <- err
	}()
	result := testwait.Receive(t, "the open over a bucket its user may not open to return", open)
	select {
	case err := <-bounding:
		t.Fatalf("the open returned after a request whose deadline, twice the open's %s wait from the server's refusal of its lookup, had ended (%v): the listener's start waits on this open before it opens /v1",
			knownBucketOpenWait, err)
	default:
	}
	counted, err := result.known, result.err
	if err != nil {
		t.Fatalf("open the counted store over a bucket its user may not open: %v", err)
	}
	t.Cleanup(counted.StopWatch)
	if lookups := refused.after(t, counting); lookups != 1 {
		t.Fatalf("the open sent the bucket's lookup %d times, want once: the listener's start waits here before it opens /v1, and each lookup the server drops costs it the whole %s wait",
			lookups, knownBucketOpenWait)
	}
	if wait := counted.openWait; wait != knownBucketOpenWait {
		t.Fatalf("a store opened with no open wait of its own gives each attempt %s, want knownBucketOpenWait's %s: the open's one attempt waits longer than the listener's start should wait before it opens /v1",
			wait, knownBucketOpenWait)
	}
	var opening nats.JetStreamContext
	select {
	case opening = <-openings:
	default:
		t.Fatal("the open made no attempt through a JetStream context of its own (withKnownSessionOpenings)")
	}
	if wait := jetStreamMaxWait(t, opening); wait != counted.openWait {
		t.Fatalf("the open's attempt asks through a JetStream context whose requests wait %s, want the store's open wait, %s: the listener's start waits that long here before it opens /v1",
			wait, counted.openWait)
	}

	conn, err := testnats.ConnectSeed(t, grant.URL, seed)
	if err != nil {
		t.Fatalf("connect as the user whose grant does not carry the bucket: %v", err)
	}
	bustest.Fixture(conn)
	t.Cleanup(conn.Close)
	logs := &lockedWriter{}
	logged := logs.String

	known, err := OpenKnownSessions(t.Context(), conn,
		WithKnownSessionReplicas(1),
		WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))),
		withKnownSessionRetry(100*time.Millisecond, 500*time.Millisecond))
	if err != nil {
		t.Fatalf("open the store over a bucket its user may not open: %v", err)
	}
	if known == nil {
		t.Fatal("no store over a bucket its user may not open; the listener has nothing to answer reads with")
	}
	t.Cleanup(known.StopWatch)

	ready := make(chan error, 1)
	go func() { ready <- known.WaitForCacheReady(t.Context()) }()
	if err := testwait.Receive(t, "WaitForCacheReady over a bucket that is not open to answer", ready); err != nil {
		t.Fatalf("WaitForCacheReady over a bucket that is not open: %v, want nil", err)
	}
	if known.Opened() {
		t.Fatal("the store reports its bucket open once WaitForCacheReady answered, before any grant carried the bucket")
	}

	const denied = "ses_denied_bucket"
	topic := "notifications.team.deploy-squad"
	if err := known.RecordWithin(testwait.Context(t), KnownSession{SessionID: denied, Topics: []string{topic}}, nil); err != nil {
		t.Fatalf("RecordWithin over a bucket that is not open: %v, want nil", err)
	}
	if record, ok := known.Get(denied); ok {
		t.Errorf("Get over a bucket that is not open answered %#v, want no record", record)
	}
	if got := matchedIDs(known, topic); len(got) != 0 {
		t.Errorf("Match over a bucket that is not open answered %v, want none", got)
	}
	if warnings := strings.Count(logged(), "level=WARN"); warnings != 1 {
		t.Fatalf("the store logged %d WARN lines over a bucket it may not open, want the one that names it:\n%s", warnings, logged())
	}

	grant.Grant(t, knownBucketGrant()...)

	testwait.Until(t, "the store to open its bucket by an attempt of its own once the grant arrived, with no restart", func() (*lockedWriter, bool) {
		return logs, known.Opened()
	})
	logtest.AwaitLogged(t, logs, "the store's line that it opened its bucket once the grant arrived", "the known-session bucket is open")
	if err := known.RecordWithin(testwait.Context(t), KnownSession{SessionID: denied, Topics: []string{topic}}, nil); err != nil {
		t.Fatalf("record once the grant arrived: %v", err)
	}
	record, ok := known.Get(denied)
	if !ok {
		t.Fatal("the store holds no record of the session written once the grant arrived")
	}
	if !slices.Equal(record.Topics, []string{topic}) {
		t.Errorf("the record's topics are %v, want the written %q", record.Topics, topic)
	}
	if warnings := strings.Count(logged(), "level=WARN"); warnings != 1 {
		t.Errorf("the store logged %d WARN lines, want the one the first failed open wrote and none per attempt:\n%s", warnings, logged())
	}
	if opens := strings.Count(logged(), "the known-session bucket is open"); opens != 1 {
		t.Errorf("the store logged the open %d times, want one line:\n%s", opens, logged())
	}
}

const knownLookupSubject = "$JS.API.STREAM.INFO.KV_" + bus.KnownSessionBucket

const refusalMark = "session.test.refusal-mark"

type refusals struct {
	mu      sync.Mutex
	lookups int
	marked  bool
}

func (r *refusals) handle(_ *nats.Conn, _ *nats.Subscription, err error) {
	if !errors.Is(err, nats.ErrPermissionViolation) {
		return
	}
	subject, ok := bus.RefusedPublishSubject(err)
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch subject {
	case knownLookupSubject:
		r.lookups++
	case refusalMark:
		r.marked = true
	}
}

func (r *refusals) refusedLookup() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lookups > 0
}

func (r *refusals) after(t testing.TB, conn *nats.Conn) int {
	t.Helper()
	if err := conn.Publish(refusalMark, nil); err != nil {
		t.Fatalf("publish the refusal mark: %v", err)
	}
	waitFor(t, "the server to refuse the refusal mark", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.marked
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lookups
}

func jetStreamMaxWait(t testing.TB, js nats.JetStreamContext) time.Duration {
	t.Helper()
	v := reflect.ValueOf(js)
	for v.Kind() == reflect.Struct {
		wrapped := v.FieldByName("JetStreamContext")
		if wrapped.Kind() != reflect.Interface {
			t.Fatalf("%s embeds no JetStreamContext: no nats.go context to read the wait of", v.Type())
		}
		v = wrapped.Elem()
	}
	var wait reflect.Value
	if v.Kind() == reflect.Pointer && v.Type().Elem().PkgPath() == "github.com/nats-io/nats.go" && v.Type().Elem().Name() == "js" {
		if opts := v.Elem().FieldByName("opts"); opts.Kind() == reflect.Pointer && !opts.IsNil() {
			wait = opts.Elem().FieldByName("wait")
		}
	}
	if !wait.IsValid() || wait.Type() != reflect.TypeFor[time.Duration]() {
		t.Fatalf("no wait read from %T, whose innermost context is %s: nats.go keeps a legacy context's MaxWait in js.opts.wait, a time.Duration", js, v.String())
	}
	return time.Duration(wait.Int())
}

func openKnownFillingStore(t *testing.T, uri, seed string) *KnownSessions {
	t.Helper()
	client := bustest.HeldClient(t, uri, bus.WithEnvironment(testnats.SeedOnly(seed)))
	return openKnownOn(t, bustest.Fixture(client.Connection()), time.Now)
}

func TestABucketOpenedAfterTheStartAnswersTheRecordsItHolds(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, knownBucketGrant()...)
	conn, err := testnats.ConnectSeed(t, grant.URL, seed)
	if err != nil {
		t.Fatalf("connect as the user whose grant carries the bucket: %v", err)
	}
	bustest.Fixture(conn)
	t.Cleanup(conn.Close)

	const records = 12
	const topic = "notifications.team.late-open"
	filling := openKnownFillingStore(t, grant.URL, seed)
	ctx := testwait.Context(t)
	for index := range records {
		id := fmt.Sprintf("ses_late_open_%04d", index)
		if err := filling.RecordWithin(ctx, KnownSession{SessionID: id, Topics: []string{topic}}, nil); err != nil {
			t.Fatalf("write the record of %s: %v", id, err)
		}
	}
	if err := filling.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("the filling store's cache did not become ready: %v", err)
	}
	if held := len(matchedIDs(filling, topic)); held != records {
		t.Fatalf("the bucket holds %d records, want the %d written: this test proves nothing about a cache filled before the store answers", held, records)
	}
	filling.StopWatch()

	grant.Grant(t, "nothing.this.store.uses")
	second := newGate(t)
	var beforeMu sync.Mutex
	beforeCalls := 0
	known, err := OpenKnownSessions(t.Context(), conn,
		WithKnownSessionReplicas(1),
		withKnownSessionRetry(100*time.Millisecond, 500*time.Millisecond),
		withKnownSessionWatch(kvwatch.WithBeforeApply(func(kvwatch.Read) {
			beforeMu.Lock()
			beforeCalls++
			hold := beforeCalls == 2
			beforeMu.Unlock()
			if hold {
				second.pass(func() {})
			}
		})))
	if err != nil {
		t.Fatalf("open the store over a bucket its user may not open: %v", err)
	}
	t.Cleanup(known.StopWatch)
	if known.Opened() {
		t.Fatal("the store reports its bucket open while its user may not open it")
	}

	grant.Grant(t, knownBucketGrant()...)
	waitClosed(t, second.reached, "the late-opened watcher to hold the second scan entry before apply")
	if known.Opened() {
		t.Fatal("the store reports its bucket open while its initial scan is still incomplete")
	}
	if answered := len(matchedIDs(known, topic)); answered != 0 {
		t.Fatalf("the store answered %d records while its initial scan was still incomplete, want 0", answered)
	}
	second.open()
	waitFor(t, "the store to open its bucket by an attempt of its own once the grant arrived, with no restart", known.Opened)
	if answered := len(matchedIDs(known, topic)); answered != records {
		t.Fatalf("the store answered %d of the %d records the bucket holds at the moment it reported its bucket open; until its cache is filled a send to each of the other sessions is refused 404 no live session and a publish counts them for nothing",
			answered, records)
	}
	last := fmt.Sprintf("ses_late_open_%04d", records-1)
	if _, ok := known.Get(last); !ok {
		t.Fatalf("the store answers no record for %s, the last the bucket was given, at the moment it reported its bucket open", last)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnUnrecordedPermissionRefusalWaitsTheClientsBackoff(t *testing.T) {
	t.Parallel()
	const backoff = 100 * time.Millisecond
	uri := testnats.URL(t)
	client, err := bus.Connect([]string{uri}, bus.WithName(t.Name()), bus.WithCopiedBucketNoGrantBackoff(backoff))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	refused := fmt.Errorf("%w for Publish to %q", nats.ErrPermissionViolation,
		"$JS.API.CONSUMER.CREATE.KV_"+bus.KnownSessionBucket+".watcher")

	if wait := knownGrantWait(client.Conn, refused); wait != backoff {
		t.Errorf("an unrecorded refusal on the client's connection waits %s, want the client's backoff %s", wait, backoff)
	}
	raw := testnats.Connect(t, uri)
	t.Cleanup(raw.Close)
	if wait := knownGrantWait(raw, refused); wait != bus.CopiedBucketNoGrantBackoff {
		t.Errorf("an unrecorded refusal on a connection no client owns waits %s, want the default %s", wait, bus.CopiedBucketNoGrantBackoff)
	}
}
