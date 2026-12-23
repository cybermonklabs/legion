package store

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var registryClockStart = time.Date(2026, time.November, 22, 9, 0, 0, 0, time.UTC)

// A loop's done channel closes only once a pass in flight when its context ends has finished, and
// no pass starts after the end: the listener's shutdown waits on that channel before it drains
// NATS, so a pass's consumer delete never races the drain.
//
// The loop does no network I/O, so it runs in a testing/synctest bubble, on the real clock the
// bubble fakes: its tick comes once every goroutine of the bubble is blocked, and synctest.Wait
// says when the loop has gone as far as it can once its context has ended, so a read of done then
// proves the loop has not ended while its pass is held (testwait's "Proving an absence").
func TestALoopEndsWithItsContextOnlyAfterItsPassInFlight(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		entered := make(chan struct{})
		release := make(chan struct{})
		var released sync.Once
		releasePass := func() { released.Do(func() { close(release) }) }
		defer releasePass()
		var passes atomic.Int32
		done := everyInterval(ctx, clock.Real(), time.Minute, func() {
			if passes.Add(1) == 1 {
				close(entered)
				<-release
			}
		})
		testwait.Receive(t, "the loop's first pass", entered)
		cancel()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("the loop reported done with its pass still running")
		default:
		}
		releasePass()
		testwait.Receive(t, "the loop's end once its pass returned", done)
		if got := passes.Load(); got != 1 {
			t.Fatalf("the loop ran %d passes, want none after its context ended", got)
		}
	})
}

// The interest marker collector ends with its context, and by the time it reports done its pass's
// scan has deleted the consumer nats.go created for it: the bucket keeps only the registry's own
// cache watcher's consumer. The collector's ticks and its scan's idle bound run on a fake clock
// (openRegistry's WithTimerClock) that nothing moves: its first pass runs at its start, and its
// scan of a bucket with no key ends at the bucket's end, not at the idle bound.
func TestTheMarkerCollectorDeletesItsScansConsumerBeforeItEnds(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	registry := openRegistry(t, conn)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	consumers := func() int {
		count := 0
		for range js.ConsumerNames("KV_" + bus.InterestBucket) {
			count++
		}
		return count
	}
	if got := consumers(); got != 1 {
		t.Fatalf("the interest bucket has %d consumers before the collector, want the cache watcher's one", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := registry.StartInterestMarkerCollector(ctx, func() natsgo.JetStreamContext { return js }, time.Hour)
	cancel()
	testwait.Receive(t, "the collector's end after its context ended", done)
	if got := consumers(); got != 1 {
		t.Fatalf("the interest bucket has %d consumers after the collector ended, want the cache watcher's one", got)
	}
}

// The interest marker collector's done closes only once the Stop of its pass's scan has
// returned. That Stop unsubscribes the scan's watch, which deletes the consumer nats.go made for
// it, and the listener drains NATS once done closes, so a delete still in flight then races the
// drain (kvwatch.Watcher.End says what a drain does to such a delete). A scan hands its watcher to
// its retirement, which stops it on a goroutine of its own (kvwatch.scanFirstDelivery), so a scan
// that has returned says nothing of its Stop. The case above reads the consumer gone once done has
// closed, which a Stop the server answers at once leaves true whether or not done waited for it;
// this case holds the Stop.
//
// The collector scans a bucket with no key whose every read is answered in memory
// (heldStopBucket), so it runs whole in a testing/synctest bubble, and its context has ended
// before it starts, so its first pass, which runs at its start, is its last. Once the Stop has
// begun, synctest.Wait returns only when every other goroutine of the bubble is durably blocked:
// the collector's has then either returned, closing done, or waits for the held Stop, since
// nothing else of the pass is left to block on. A done closed by then is the collector ending with
// its scan's consumer delete still in flight. Once released, the Stop returns and done closes.
func TestTheMarkerCollectorWaitsForItsScansHeldStopBeforeItEnds(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		interests := newHeldStopBucket(t, bus.InterestBucket)
		defer interests.end()
		timers := clocktest.New(registryClockStart)
		logs := &lockedBuffer{}
		registry := &Registry{
			log:    slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
			now:    timers.Now,
			timers: timers,
		}
		registry.watcher = kvwatch.New("interest registry", interests.kv, interestCache{registry})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		done := registry.StartInterestMarkerCollector(ctx, func() natsgo.JetStreamContext { return nil }, time.Hour)
		testwait.Receive(t, "the collector's scan to stop its watch", interests.entered)
		synctest.Wait()
		select {
		case <-done:
			t.Fatalf("the interest marker collector reported done while its scan's Stop was still held: the listener drains NATS once done closes, so the scan's consumer delete would still be in flight under that drain. The collector logged:\n%s", logs)
		default:
		}
		interests.releaseStop()
		testwait.Receive(t, "the collector's end once its scan's Stop was released", done)
		if !interests.stopReturned() {
			t.Fatal("the interest marker collector reported done before its scan's Stop returned")
		}
	})
}

// The role claim reaper's done closes only once the Stop of its pass's scan has returned, for the
// collector's reason above: the listener drains NATS once it closes. A loop's done waits for the
// pass in flight (everyInterval, TestALoopEndsWithItsContextOnlyAfterItsPassInFlight), and the
// reaper's pass (ReapRoleClaims) lists the role bucket through a scan that stops its watch from
// its retirement, as the collector's does (roleClaimsUntil), so that wait covers the Stop only
// where something waits for the Stop.
//
// The reaper lists a role bucket with no claim whose every read is answered in memory
// (heldStopBucket), in a testing/synctest bubble. Its first tick is armed a whole interval after
// its start on a fake the case moves, and its context ends once the pass's Stop has begun, so
// that pass is its last. synctest.Wait then returns only when every other goroutine of the bubble
// is durably blocked: the reaper's has either returned, closing done, or waits for the held Stop.
func TestTheRoleClaimReaperWaitsForItsScansHeldStopBeforeItEnds(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		roles := newHeldStopBucket(t, bus.RoleClaimBucket)
		defer roles.end()
		timers := clocktest.New(registryClockStart)
		logs := &lockedBuffer{}
		registry := &Registry{
			roleKV: roles.kv,
			log:    slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
			now:    timers.Now,
			timers: timers,
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		const interval = time.Minute
		done := registry.StartRoleClaimReaper(ctx, func(string) bool { return true }, interval, time.Hour, time.Hour)
		timers.AwaitArmedAt(t, "the role claim reaper's first tick", registryClockStart.Add(interval))
		timers.Advance(interval)
		testwait.Receive(t, "the reaper's scan to stop its watch", roles.entered)
		cancel()
		synctest.Wait()
		select {
		case <-done:
			t.Fatalf("the role claim reaper reported done while its scan's Stop was still held: the listener drains NATS once done closes, so the scan's consumer delete would still be in flight under that drain. The reaper logged:\n%s", logs)
		default:
		}
		roles.releaseStop()
		testwait.Receive(t, "the reaper's end once its scan's Stop was released", done)
		if !roles.stopReturned() {
			t.Fatal("the role claim reaper reported done before its scan's Stop returned")
		}
	})
}

type heldStopBucket struct {
	kv   bus.KeyValue
	conn *natsgo.Conn

	entered   chan struct{}
	entering  sync.Once
	release   chan struct{}
	releasing sync.Once
	returned  atomic.Bool
}

func newHeldStopBucket(t testing.TB, bucket string) *heldStopBucket {
	t.Helper()
	conn, err := natsgo.Connect(natsgo.DefaultURL, natsgo.InProcessServer(emptyKeyList{bucket: bucket}), natsgo.NoReconnect(), natsgo.Name(t.Name()))
	if err != nil {
		t.Fatalf("connect to the stand-in of bucket %s: %v", bucket, err)
	}
	held := &heldStopBucket{conn: conn, entered: make(chan struct{}), release: make(chan struct{})}
	held.kv = bus.NewKeyValue(bucketNamed{name: bucket}, heldStopWatch{bucket: held}, emptyStreams{conn: conn, stream: emptyStream{name: "KV_" + bucket}})
	return held
}

func (b *heldStopBucket) releaseStop() { b.releasing.Do(func() { close(b.release) }) }

func (b *heldStopBucket) stopReturned() bool { return b.returned.Load() }

func (b *heldStopBucket) end() {
	b.releaseStop()
	b.conn.Close()
}

type bucketNamed struct {
	natsgo.KeyValue

	name string
}

func (b bucketNamed) Bucket() string { return b.name }

type emptyStreams struct {
	jetstream.JetStream

	conn   *natsgo.Conn
	stream emptyStream
}

func (s emptyStreams) Conn() *natsgo.Conn { return s.conn }

func (s emptyStreams) Stream(_ context.Context, name string) (jetstream.Stream, error) {
	if name != s.stream.name {
		return nil, jetstream.ErrStreamNotFound
	}
	return s.stream, nil
}

type emptyStream struct {
	jetstream.Stream

	name string
}

func (s emptyStream) CachedInfo() *jetstream.StreamInfo {
	return &jetstream.StreamInfo{Config: jetstream.StreamConfig{Name: s.name}, Created: registryClockStart}
}

type heldStopWatch struct {
	jetstream.KeyValue

	bucket *heldStopBucket
}

func (k heldStopWatch) Watch(context.Context, string, ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	updates := make(chan jetstream.KeyValueEntry, 1)
	updates <- nil
	return &heldStopWatcher{bucket: k.bucket, updates: updates}, nil
}

type heldStopWatcher struct {
	bucket  *heldStopBucket
	updates chan jetstream.KeyValueEntry
	closing sync.Once
}

func (w *heldStopWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

func (w *heldStopWatcher) Stop() error {
	w.bucket.entering.Do(func() { close(w.bucket.entered) })
	<-w.bucket.release
	w.closing.Do(func() { close(w.updates) })
	w.bucket.returned.Store(true)
	return nil
}

type emptyKeyList struct{ bucket string }

func (s emptyKeyList) InProcessConn() (net.Conn, error) {
	client, server := net.Pipe()
	go serveEmptyKeyList(server, s.bucket)
	return client, nil
}

func serveEmptyKeyList(conn net.Conn, bucket string) {
	defer conn.Close()
	const (
		info    = `INFO {"server_id":"stand-in","version":"2.10.29","proto":1,"headers":true,"max_payload":1048576}` + "\r\n"
		listed  = `{"total":0,"state":{"messages":0,"first_seq":0,"last_seq":0},"cluster":{"leader":"stand-in"}}`
		refused = `{"error":{"code":503,"description":"the stand-in answers only the list of the bucket's keys"}}`
	)
	listing := "$JS.API.STREAM.INFO.KV_" + bucket
	if _, err := io.WriteString(conn, info); err != nil {
		return
	}
	lines := bufio.NewReader(conn)
	subscriptions := map[string]string{}
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		switch {
		case len(fields) == 0:
		case fields[0] == "PING":
			if _, err := io.WriteString(conn, "PONG\r\n"); err != nil {
				return
			}
		case fields[0] == "SUB" && len(fields) >= 3:
			subscriptions[fields[1]] = fields[len(fields)-1]
		case fields[0] == "PUB" && len(fields) >= 3:
			size, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil {
				return
			}
			if _, err := io.ReadFull(lines, make([]byte, size+len("\r\n"))); err != nil {
				return
			}
			if len(fields) != 4 {
				continue
			}
			reply := fields[2]
			sid, subscribed := replySubscription(subscriptions, reply)
			if !subscribed {
				continue
			}
			answer := refused
			if fields[1] == listing {
				answer = listed
			}
			if _, err := fmt.Fprintf(conn, "MSG %s %s %d\r\n%s\r\n", reply, sid, len(answer), answer); err != nil {
				return
			}
		}
	}
}

func replySubscription(subscriptions map[string]string, reply string) (string, bool) {
	for subject, sid := range subscriptions {
		if subject == reply {
			return sid, true
		}
		if prefix, wild := strings.CutSuffix(subject, ".*"); wild && strings.HasPrefix(reply, prefix+".") && !strings.Contains(reply[len(prefix)+1:], ".") {
			return sid, true
		}
	}
	return "", false
}
