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

// knownBucketGrant is the publish grant a NATS user needs to open the known-session bucket,
// watch it and write it. A listener's user carries these where its hub's grant carries the
// bucket, and none of them where it does not, which is the listener below.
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

// An attempt to open the bucket while nats.go reconnects the connection fails by name: as
// bus.ErrReconnecting, the bus's name for nats.go's refusal of the send, or as
// bus.ErrRequestLostWithConnection, when the connection's life the call took ends first. The bus
// answers a call made while the connection is down as it answers one the drop cut off (watchedBy),
// and that life can end first when the call took it in the drain's lag after the drop. What must
// not come is nats.go's own words for the refused lookup
// (`nats: key-value requires at least server version 2.6.2`, since a reconnecting connection
// reports no server version), which name neither. The start's one WARN carries its own attempt's
// error, which can be either of the two whatever the first attempt answered.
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
	if _, err := openKnownBucket(context.Background(), client.Conn, 1, opening, knownBucketServeWait); !errors.Is(err, bus.ErrReconnecting) && !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the open while NATS reconnects failed with %v, want %v or %v", err, bus.ErrReconnecting, bus.ErrRequestLostWithConnection)
	}

	logs := &lockedWriter{}
	known, err := OpenKnownSessions(t.Context(), client.Conn, append(givenUpKnownOptions(t),
		WithKnownSessionReplicas(1),
		WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))),
		// The retry waits an hour, so the start's own attempt is the one the WARN reports.
		withKnownSessionRetry(time.Hour, time.Hour))...)
	if err != nil {
		t.Fatalf("open the store while NATS reconnects: %v", err)
	}
	t.Cleanup(known.StopWatch)
	warned := logs.Lines("the known-session bucket is not open")
	reconnecting := bus.Reconnecting(nats.ErrConnectionReconnecting).Error()
	if refused, lost := strings.Contains(warned, reconnecting), strings.Contains(warned, bus.ErrRequestLostWithConnection.Error()); refused == lost {
		t.Fatalf("the start's WARN reads %q, want it to name exactly one of %q and %q", warned, reconnecting, bus.ErrRequestLostWithConnection)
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
func TestAKnownSessionStoreOpensItsDeniedBucketOnceTheGrantArrives(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "nothing.this.store.uses")

	// A store of the row's own, on a connection of its own whose refusals the row counts, with a
	// retry an hour away, so the open is the only thing that sends the lookup.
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
	// The open has returned, so its attempt has handed its JetStream context over already.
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
		// Shorten the retry for unanswered opens. This raw connection does not trigger the
		// ten-minute grant backoff used by the listener's bus client.
		withKnownSessionRetry(100*time.Millisecond, 500*time.Millisecond))
	if err != nil {
		t.Fatalf("open the store over a bucket its user may not open: %v", err)
	}
	if known == nil {
		t.Fatal("no store over a bucket its user may not open; the listener has nothing to answer reads with")
	}
	t.Cleanup(known.StopWatch)

	// The gate waits for nothing over a bucket that is not open. It is asked under a live context
	// that names no deadline, as the listener's start asks it under a budget of its own, so a gate
	// that waited would not answer, and the wait for its answer would fail at the test's give-up,
	// naming it. It answers while the bucket is still not open, since no grant has come.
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

	// The reading is the store's log, so a give-up prints what the store said of its bucket.
	testwait.Until(t, "the store to open its bucket by an attempt of its own once the grant arrived, with no restart", func() (*lockedWriter, bool) {
		return logs, known.Opened()
	})
	// Opened is the watcher's first pass delivered, and the line is written by the goroutine that
	// waited for it, so the two are not ordered: wait for the line before counting it.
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

// knownLookupSubject is the request a lookup of the known-session bucket sends:
// nats.go's JetStreamContext.KeyValue reads the bucket's stream.
const knownLookupSubject = "$JS.API.STREAM.INFO.KV_" + bus.KnownSessionBucket

// refusalMark is a subject the row publishes to on a connection whose user may publish nowhere it
// names, so the server refuses it after every publish the connection sent before it.
const refusalMark = "session.test.refusal-mark"

// refusals counts the publishes the server refused a connection, from the permissions violations
// it reports to the connection's error handler (nats.ErrorHandler). The server refuses a
// connection's publishes in the order the connection sent them, and nats.go hands the reports to
// the handler one at a time in the order it read them.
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

// refusedLookup reports whether the server has refused a lookup of the bucket.
func (r *refusals) refusedLookup() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lookups > 0
}

// after is how many lookups of the bucket the server refused conn before it refused a publish to
// refusalMark sent now, so every lookup conn sent before this call is counted, however long the
// reports took to arrive.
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

// jetStreamMaxWait is the wait nats.go gives each request through js that names no wait or
// deadline of its own (nats.go@v1.56.1-0.20261214110948-3817e088bf1f jsm.go:1874-1880): the
// MaxWait js was built with, or nats.go's default of 5 s (js.go:303, :318). nats.go keeps it in an
// unexported field, js.opts.wait (js.go:253-276), and exports no reading of it, so it is read
// through reflect, whose Value.Int reads an unexported field, under the bus's wrappers, each of
// which embeds the context it wraps as JetStreamContext. It is read exactly, and not from a pull
// request's expiry, which is the time left to that wait less the smaller of a tenth of it and 5 s
// (js.go:3301-3313), read as the request is sent: a stall before the send shortens it, so a longer
// wait can read as a shorter one.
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

// A bucket opened after the start answers the records it already holds from the moment the store
// reports it open. The store is what the send route reads to tell a session Envoy knows from one
// it does not (cmd/listener/api.go, sendHandler) and what a publish counts its recipients
// against, so a store that reports an open bucket over a cache no watcher has filled answers
// `404 no live session` for a session the bucket knows and counts a publish's recipients low -
// the two failures the store exists to prevent, arriving at the moment the grant lands. The
// listener's start keeps that from happening by waiting on WaitForCacheReady before it opens /v1
// (cmd/listener/main.go); nothing waits on the attempt that opens the bucket later, so the store
// itself must not answer before its cache is filled.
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

	// The records a listener started before the grant finds waiting for it. Enough of them that
	// one watcher pass over the bucket is work: a cache filled before the store answers is the
	// whole question, and a handful of records would be filled whether it waits or not.
	const records = 2000
	const topic = "notifications.team.late-open"
	filling, err := OpenKnownSessions(t.Context(), conn, append(givenUpKnownOptions(t), WithKnownSessionReplicas(1))...)
	if err != nil {
		t.Fatalf("open the store that fills the bucket: %v", err)
	}
	for index := range records {
		id := fmt.Sprintf("ses_late_open_%04d", index)
		if err := filling.RecordWithin(testwait.Context(t), KnownSession{SessionID: id, Topics: []string{topic}}, nil); err != nil {
			t.Fatalf("write the record of %s: %v", id, err)
		}
	}
	cacheReady(t, filling)
	if held := len(matchedIDs(filling, topic)); held != records {
		t.Fatalf("the bucket holds %d records, want the %d written: this test proves nothing about a cache filled before the store answers", held, records)
	}
	filling.StopWatch()

	// The grant goes away, as it is away on every listener started before it is applied.
	grant.Grant(t, "nothing.this.store.uses")
	// The scan is held at its second entry, not its first, so the first is in the cache while it is
	// held: a store that answered before its scan was whole would answer that record.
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

// A permission refusal the bus recorded no wait for - a refused watcher create, or a refusal whose
// recorded wait ran out before the store read it - waits the backoff of the bus client that owns
// the connection (bus.WithCopiedBucketNoGrantBackoff), and bus.CopiedBucketNoGrantBackoff on a
// connection no client owns. It catches a store that waits the ten-minute default on a client
// whose backoff is shorter, as the listener's test build sets it: the start's attempt
// (OpenKnownSessions), the background repair (repairUntilStopped) and a move (Rewatch) each wait
// knownGrantWait after such a refusal.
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
