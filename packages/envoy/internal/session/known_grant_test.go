package session

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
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

// The WARN is the only line a listener logs of a known-session bucket that is missing at its start.
func TestAStoreThatOpensOverAMissingBucketNamesTheDeploymentsRepair(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, want, never string
		options           []KnownSessionsOption
	}{
		{"set to restore", "#recovery-of-the-hub", "buckets create", []KnownSessionsOption{WithKnownSessionBucketRepair("restore")}},
		{"unset", "--break-glass", "#recovery-of-the-hub", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, err := bus.Connect([]string{testnats.URL(t)}, append(givenUpWallOptions(t), bus.WithName(t.Name()))...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			logs := &lockedWriter{}
			known, err := OpenKnownSessions(t.Context(), client.Conn, append(append(givenUpKnownOptions(t),
				WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))),
				withKnownSessionRetry(time.Hour, time.Hour)), row.options...)...)
			if err != nil {
				t.Fatalf("open the store over a server without its bucket: %v", err)
			}
			t.Cleanup(known.StopWatch)
			if !known.BucketMissing() {
				t.Fatalf("control: the store does not report its bucket missing; its log:\n%s", logs.String())
			}
			if warned := logs.Lines("the known-session bucket is not open"); !strings.Contains(warned, row.want) || strings.Contains(warned, row.never) {
				t.Fatalf("the start's WARN reads %q, want it to name %q and not %q", warned, row.want, row.never)
			}
		})
	}
}

// A store whose NATS user may not open the bucket opens all the same, within one attempt's wait:
// it stops no start, waits for no cache, answers no record and writes nothing, and says so once.
// When the grant arrives an attempt of its own opens the bucket, with no restart, and the store
// writes and reads from then on. The grant names none of the bucket's subjects. The store that opens
// late uses a bus client, as the listener does. The store that is counted uses a raw NATS
// connection, so its denied request times out instead of returning a permission refusal at once.
//
// That the open costs one attempt's wait is two facts, both read on a store of the row's
// own whose retry waits on a clock that the test moves only once the grant has arrived. That the
// open made one attempt and sent nothing else is read from the publishes the server refused that
// store's connection, in order, up to a mark published once the open and the cache gate
// (WaitForCacheReady) returned, so a request that the gate sends is counted too: the grant carries
// no subject the store asks on. The store below retries every 100 ms, and its retry's lookups would
// race the count; its one log line is no count, since a start writes it once however many attempts
// it makes. That the attempt
// waits knownBucketOpenWait, and not nats.go's five seconds or the serve wait, is read from the
// store's open wait and from the wait of the attempt's own JetStream context (knownJetStream), so
// an attempt without that wait fails the row. The store hands the row that context before the
// attempt sends anything, and asks through the one the row hands back (withKnownSessionOpenings),
// which counts each call that sends a request: the attempt's one request must be KeyValue, which
// takes no wait of its own, so it waits the context's. That wait is this row's subject, so the
// store is opened with no open wait of the test's. Once the grant has arrived, a retry opens this
// store too, whose first open drew no answer.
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
	type opened struct {
		known *KnownSessions
		err   error
	}
	open := make(chan opened, 1)
	openings := make(chan *countedOpening, 1)
	unanswered := &lockedWriter{}
	const retryAfter = time.Hour + time.Second
	retry := clocktest.New(time.Now())
	serveWait := untilGiveUp(t)
	go func() {
		known, err := OpenKnownSessions(t.Context(), counting,
			WithKnownSessionReplicas(1),
			WithKnownSessionLogger(slog.New(slog.NewTextHandler(unanswered, nil))),
			WithKnownSessionServeWait(serveWait),
			WithKnownSessionTimers(retry),
			withKnownSessionRetry(retryAfter, retryAfter),
			withKnownSessionOpenings(func(opening nats.JetStreamContext) nats.JetStreamContext {
				counted := &countedOpening{JetStreamContext: opening}
				select {
				case openings <- counted:
				default:
				}
				return counted
			}))
		open <- opened{known, err}
	}()
	waitFor(t, "the server to refuse the open's lookup", refused.refusedLookup)
	result := testwait.Receive(t, "the open over a bucket its user may not open to return", open)
	counted, err := result.known, result.err
	if err != nil {
		t.Fatalf("open the counted store over a bucket its user may not open: %v", err)
	}
	t.Cleanup(counted.StopWatch)
	if warnings := strings.Count(unanswered.String(), "level=WARN"); warnings != 1 {
		t.Fatalf("the store logged %d WARN lines over a lookup that drew no answer, want the one that names its bucket:\n%s", warnings, unanswered.String())
	}
	cacheReady(t, "WaitForCacheReady over a bucket that is not open to answer while the store's clock is held", counted)
	if sent := refused.after(t, counting); !slices.Equal(sent, []string{knownLookupSubject}) {
		t.Fatalf("the open and the cache gate sent %q, want the bucket's lookup %s once and nothing else: the listener's start waits here before it opens /v1, and each request the server drops costs it the whole %s wait",
			sent, knownLookupSubject, knownBucketOpenWait)
	}
	if wait := counted.openWait; wait != knownBucketOpenWait {
		t.Fatalf("a store opened with no open wait of its own gives each attempt %s, want knownBucketOpenWait's %s: the open's one attempt waits longer than the listener's start should wait before it opens /v1",
			wait, knownBucketOpenWait)
	}
	var opening *countedOpening
	select {
	case opening = <-openings:
	default:
		t.Fatal("the open made no attempt through a JetStream context of its own (withKnownSessionOpenings)")
	}
	if calls := opening.sent(); !slices.Equal(calls, []string{"KeyValue"}) {
		t.Fatalf("the open's attempt asked its JetStream context for %q, want KeyValue once and nothing else: KeyValue takes no wait of its own, so its one request waits the context's wait", calls)
	}
	if wait := jetStreamMaxWait(t, opening.JetStreamContext); wait != counted.openWait {
		t.Fatalf("the open's attempt asks through a JetStream context whose requests wait %s, want the store's open wait, %s: the listener's start waits that long here before it opens /v1",
			wait, counted.openWait)
	}

	conn := lateGrantConn(t, grant.URL, seed)
	logs := &lockedWriter{}
	logged := logs.String

	known, err := OpenKnownSessions(t.Context(), conn, append(givenUpKnownOptions(t),
		WithKnownSessionReplicas(1),
		WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))),
		withKnownSessionRetry(100*time.Millisecond, 500*time.Millisecond))...)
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
	over, end := context.WithCancel(t.Context())
	end()
	if err := known.WaitForCacheReady(over); err != nil {
		t.Fatalf("WaitForCacheReady over a bucket that is not open, under a context already over: %v, want nil: the gate waited rather than answering at once", err)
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
	if err := register(t, known, KnownSession{SessionID: denied, Topics: []string{topic}}); err != nil {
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

	counted.openWait = untilGiveUp(t)
	testwait.Until(t, "the store whose first open drew no answer to open its bucket by a retry of its own", func() (bool, bool) {
		if counted.Opened() {
			return true, true
		}
		retry.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			due := now.Add(retryAfter)
			return due, slices.ContainsFunc(armed, due.Equal)
		})
		return false, false
	})
	if _, ok := counted.Get(denied); !ok {
		t.Error("the store whose first open drew no answer holds no record of the session written before it opened")
	}
}

func lateGrantConn(t *testing.T, uri, seed string) *nats.Conn {
	t.Helper()
	client, err := bus.Connect([]string{uri}, append(givenUpOptions(t),
		bus.WithEnvironment(testnats.SeedOnly(seed)),
		bus.WithCopiedBucketNoGrantBackoff(100*time.Millisecond))...)
	if err != nil {
		t.Fatalf("connect as the user whose grant changes: %v", err)
	}
	t.Cleanup(client.Close)
	return bustest.Fixture(client.Conn)
}

const knownLookupSubject = "$JS.API.STREAM.INFO.KV_" + bus.KnownSessionBucket

const refusalMark = "session.test.refusal-mark"

type refusals struct {
	mu        sync.Mutex
	published []string
	marked    bool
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
	switch {
	case subject == refusalMark:
		r.marked = true
	case !r.marked:
		r.published = append(r.published, subject)
	}
}

func (r *refusals) refusedLookup() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Contains(r.published, knownLookupSubject)
}

func (r *refusals) after(t testing.TB, conn *nats.Conn) []string {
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
	return slices.Clone(r.published)
}

type countedOpening struct {
	nats.JetStreamContext
	mu    sync.Mutex
	calls []string
}

func (c *countedOpening) called(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, name)
}

func (c *countedOpening) sent() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

func (c *countedOpening) KeyValue(bucket string) (nats.KeyValue, error) {
	c.called("KeyValue")
	return c.JetStreamContext.KeyValue(bucket)
}

func (c *countedOpening) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	c.called("StreamInfo")
	return c.JetStreamContext.StreamInfo(stream, opts...)
}

func (c *countedOpening) StreamNameBySubject(subject string, opts ...nats.JSOpt) (string, error) {
	c.called("StreamNameBySubject")
	return c.JetStreamContext.StreamNameBySubject(subject, opts...)
}

func (c *countedOpening) AccountInfo(opts ...nats.JSOpt) (*nats.AccountInfo, error) {
	c.called("AccountInfo")
	return c.JetStreamContext.AccountInfo(opts...)
}

func (c *countedOpening) CreateKeyValue(cfg *nats.KeyValueConfig) (nats.KeyValue, error) {
	c.called("CreateKeyValue")
	return c.JetStreamContext.CreateKeyValue(cfg)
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
	conn := lateGrantConn(t, grant.URL, seed)

	const records = 12
	const topic = "notifications.team.late-open"
	filling := openKnownFillingStore(t, grant.URL, seed)
	ctx := testwait.Context(t)
	for index := range records {
		id := fmt.Sprintf("ses_late_open_%04d", index)
		if err := register(t, filling, KnownSession{SessionID: id, Topics: []string{topic}}); err != nil {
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
	known, err := OpenKnownSessions(t.Context(), conn, append(givenUpKnownOptions(t),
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
		})))...)
	if err != nil {
		t.Fatalf("open the store over a bucket its user may not open: %v", err)
	}
	t.Cleanup(known.StopWatch)
	if known.Opened() {
		t.Fatal("the store reports its bucket open while its user may not open it")
	}

	grant.Grant(t, knownBucketGrant()...)
	testwait.Receive(t, "the late-opened watcher to hold the second scan entry before apply", second.reached)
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

type denyingNATS struct {
	mu    sync.Mutex
	asked []string
}

func (d *denyingNATS) InProcessConn() (net.Conn, error) {
	client, server := net.Pipe()
	go d.serve(server)
	return client, nil
}

func (d *denyingNATS) serve(conn net.Conn) {
	defer conn.Close()
	if _, err := io.WriteString(conn, `INFO {"server_id":"stand-in","version":"2.10.29","proto":1,"headers":true,"max_payload":1048576}`+"\r\n"); err != nil {
		return
	}
	lines := bufio.NewReader(conn)
	connected := false
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] == "CONNECT" {
			continue
		}
		if connected {
			d.record(strings.Join(fields[:min(len(fields), 2)], " "))
		}
		answer := ""
		switch fields[0] {
		case "PING":
			connected = true
			answer = "PONG\r\n"
		case "PUB", "HPUB":
			size, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil {
				return
			}
			if _, err := io.CopyN(io.Discard, lines, int64(size+len("\r\n"))); err != nil {
				return
			}
			answer = fmt.Sprintf("-ERR 'Permissions Violation for Publish to %q'\r\n", fields[1])
		default:
			continue
		}
		if _, err := io.WriteString(conn, answer); err != nil {
			return
		}
	}
}

func (d *denyingNATS) record(line string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.asked = append(d.asked, line)
}

func (d *denyingNATS) recorded() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.asked)
}

// The listener's start waits for the open, and then for the cache gate, before it opens /v1. In a
// testing/synctest bubble the clock moves only while every goroutine waits, so each span is exact
// on a machine of any speed, and every wait shows, a bare sleep among them; a slow computation or a
// blocking system call does not, since the clock stands still meanwhile. The store runs with its
// own retry, and the gate is asked for the first time here, under a context with a deadline, as the
// start's is.
//
// What the store sent is read as soon as the gate has answered, for the waits that the bubble's
// clock does not see. nats.go's Request, NextMsg and FlushTimeout take their timers from a pool
// that the whole process shares: one of them in the open or the gate could wait on a timer of
// another test, or could leave the pool a timer of this bubble, and a test outside it that took
// that timer would crash under its own name. FlushTimeout sends a PING, and NextMsg needs a
// subscription of its own, whose SUB is sent: this row fails for both. A lookup sent by Request
// sends the same two lines as the right one:
// TestAKnownSessionStoreOpensItsDeniedBucketOnceTheGrantArrives, which wants KeyValue called once,
// fails for it by name.
// If this test fails because it is brittle, delete it.
func TestADeniedKnownBucketHoldsTheStartForOneLookupsWaitAndNoLonger(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		server := &denyingNATS{}
		conn, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(server), nats.NoReconnect(),
			nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
		if err != nil {
			t.Fatalf("connect to the server that refuses each publish: %v", err)
		}
		defer conn.Close()

		var known *KnownSessions
		var openErr, gateErr error
		began := time.Now()
		testwait.Returns(t, "the open over a bucket its user may not open to return", func() {
			known, openErr = OpenKnownSessions(t.Context(), conn,
				WithKnownSessionLogger(slog.New(slog.NewTextHandler(&lockedWriter{}, nil))))
		})
		opened := time.Now()
		defer known.StopWatch()
		start, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		testwait.Returns(t, "WaitForCacheReady over a bucket that is not open to answer", func() { gateErr = known.WaitForCacheReady(start) })
		answered := time.Now()

		synctest.Wait()
		sent := server.recorded()
		if openErr != nil || gateErr != nil {
			t.Fatalf("over a bucket its user may not open, the open answered %v and WaitForCacheReady %v, want nil from both", openErr, gateErr)
		}
		if took := opened.Sub(began); took != knownBucketOpenWait {
			t.Fatalf("the open held the start for %s, want its one lookup's wait, %s, and no longer", took, knownBucketOpenWait)
		}
		if took := answered.Sub(opened); took != 0 {
			t.Fatalf("WaitForCacheReady held the start for %s over a bucket that is not open, want it to wait for nothing", took)
		}
		if len(sent) != 2 || !strings.HasPrefix(sent[0], "SUB "+nats.InboxPrefix) || sent[1] != "PUB "+knownLookupSubject {
			t.Fatalf("the open and the cache gate sent %q, want the subscription that takes the lookup's answer, then the lookup %s, and nothing else", sent, knownLookupSubject)
		}
	})
}
