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

// registryClockStart is where a fake clock a case hands the registry (WithClock, WithTimerClock),
// or the role claim scan (openOnScanClock, role_claim_scan_test.go,
// TestOpenFailsWhenTheRoleRevisionScanStalls), stands until the case moves it. The moment means
// nothing of its own: a case states a row's age, a loop its tick and the scan its deadline against
// that clock and never against the machine's.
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
		// A case that fails before it releases the pass still lets the loop return, so the bubble
		// ends with no goroutine left blocked in it.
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
		// Every goroutine of the bubble but this one is durably blocked once Wait returns, the
		// loop's own in its held pass, so a done closed on the context's end alone is closed by now.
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
		// A case that fails with the Stop still held still releases it and closes the bucket's
		// connection, so the bubble ends with no goroutine left blocked in it.
		defer interests.end()
		// The collector's ticks, its scan's idle bound and its retirement's drain run on a fake
		// that nothing moves: the scan ends at the bucket's end, and the pass is the start's.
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
		// A pass over a bucket with no live key purges nothing, so it never sends on js.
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
// its retirement, as the collector's does (roleRecordsUntil), so that wait covers the Stop only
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
		// Released and closed whether the case passes or fails, as in the collector's case.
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
		// A bucket with no claim gives isAlive, the session TTL and the live window nothing to
		// decide.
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

// nats.go deletes a watch's consumer when the context it was created under ends. That context
// must therefore stay live through the held explicit Stop, even after the reaper's parent ends.
func TestTheRoleReaperCancelsItsWatchOnlyAfterItsScansStopReturns(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		roles := newHeldStopBucket(t, bus.RoleClaimBucket)
		defer roles.end()
		timers := clocktest.New(registryClockStart)
		logs := &lockedBuffer{}
		registry := &Registry{
			roleKV: roles.kv,
			log:    slog.New(slog.NewTextHandler(logs, nil)),
			now:    timers.Now,
			timers: timers,
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		returned := make(chan error, 1)
		go func() {
			_, err := registry.ReapRoleClaims(ctx, func(string) bool { return true }, time.Hour, time.Hour)
			returned <- err
		}()
		testwait.Receive(t, "the reaper's explicit scan Stop", roles.entered)
		cancel()
		if err := roles.watchCtx.Err(); err != nil {
			t.Fatalf("the watch's context ended with its explicit Stop still held: %v", err)
		}
		roles.releaseStop()
		if err := testwait.Receive(t, "the reap after its explicit Stop", returned); err != nil {
			t.Fatal(err)
		}
		if err := roles.watchCtx.Err(); err != context.Canceled {
			t.Fatalf("the watch's context after Stop: %v, want canceled", err)
		}
	})
}

// The role copy check joins the Stop of every scan it opens before it ends: the uncertified scan of
// its first attempt holds that attempt, and the attempt tried again after kvwatch.RereadDelay holds
// the check's end the same way, whether the loop's context or the attempt's deadline ends it.
func TestTheRoleCopyCheckJoinsEveryScanStopBeforeItEnds(t *testing.T) {
	t.Parallel()
	for _, ending := range []string{"loop context", "attempt deadline"} {
		t.Run(ending, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				roles := newHeldStopBucket(t, bus.RoleClaimBucket)
				defer roles.end()
				roles.releaseStop()
				first := &heldStopBucket{entered: make(chan struct{}), release: make(chan struct{})}
				second := &heldStopBucket{entered: make(chan struct{}), release: make(chan struct{})}
				defer first.releaseStop()
				defer second.releaseStop()
				watches := &roleCheckStopWatches{KeyValue: roles.kv.WatchHandle(), scans: []*heldStopBucket{first, second}}
				kv := bus.NewKeyValue(roles.kv.Legacy(), watches, roles.kv.Streams())
				timers := clocktest.New(registryClockStart)
				logs := &lockedBuffer{}
				registry := &Registry{roleKV: kv, now: timers.Now, timers: timers,
					log: slog.New(slog.NewTextHandler(logs, nil))}
				registry.roleHolders = newRoleHolderCopy(registry)
				registry.roleWatcher = kvwatch.New("role claims", kv, roleCache{registry},
					kvwatch.WithNow(timers.Now), kvwatch.WithStreamProbeInterval(0),
					kvwatch.WithAfterFunc(func(d time.Duration, f func()) kvwatch.Timer { return timers.AfterFunc(d, f) }))
				registry.roleWatcher.Start()
				defer registry.roleWatcher.End(context.Background())
				synctest.Wait()
				if !registry.roleWatcher.Following() || registry.RoleClaimRepair().Completed == 0 {
					t.Fatal("the role copy did not finish its initial whole read")
				}
				watches.hold = true
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				done := registry.StartRoleCopyCheck(ctx, timers)
				requireHeld := func(n int, what string) {
					t.Helper()
					synctest.Wait()
					if len(watches.contexts) != n {
						t.Fatalf("the check opened %d scan watches, want %d", len(watches.contexts), n)
					}
					if err := watches.contexts[n-1].Err(); err != nil {
						t.Fatalf("%s's context ended before its Stop returned: %v", what, err)
					}
					select {
					case <-done:
						t.Fatalf("the role copy check ended with %s's Stop still held", what)
					default:
					}
				}
				testwait.Receive(t, "the first attempt's scan Stop", first.entered)
				requireHeld(1, "the first attempt's scan")
				first.releaseStop()
				synctest.Wait()
				if err := watches.contexts[0].Err(); err != context.Canceled || !first.stopReturned() {
					t.Fatalf("the first scan's context after its Stop = %v, Stop returned %v; want canceled after a returned Stop", err, first.stopReturned())
				}
				timers.Advance(kvwatch.RereadDelay)
				testwait.Receive(t, "the second attempt's scan Stop", second.entered)
				requireHeld(2, "the second attempt's scan")
				if ending == "attempt deadline" {
					timers.Advance(roleCopyCheckDeadline)
				}
				cancel()
				requireHeld(2, "the second attempt's scan")
				second.releaseStop()
				testwait.Receive(t, "the role copy check after every scan Stop returned", done)
				for i, ctx := range watches.contexts {
					if err := ctx.Err(); err != context.Canceled {
						t.Fatalf("scan %d's context after its Stop = %v, want canceled", i, err)
					}
				}
				if !second.stopReturned() {
					t.Fatal("the check ended before the second scan's Stop returned")
				}
			})
		})
	}
}

// roleCheckStopWatches answers the bucket's watches through its handle until hold is set, and then
// hands each scan watch a watcher of the next of scans, the last one for every watch after it.
type roleCheckStopWatches struct {
	jetstream.KeyValue
	scans    []*heldStopBucket
	hold     bool
	contexts []context.Context
}

func (k *roleCheckStopWatches) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	if !k.hold {
		return k.KeyValue.Watch(ctx, keys, opts...)
	}
	k.contexts = append(k.contexts, ctx)
	bucket := k.scans[min(len(k.contexts), len(k.scans))-1]
	return (heldStopWatch{bucket: bucket}).Watch(ctx, keys, opts...)
}

// heldStopBucket is a bucket with no key whose every read a scan makes is answered in memory, so
// a loop whose pass scans it runs whole in a testing/synctest bubble and synctest.Wait says when
// that loop has gone as far as it can. Its stream, read for its state
// (bus.KeyValue.ReadStreamState), is an empty one its handle's jetstream context answers itself
// (emptyStreams). The list of its keys (bus.KeyValue.StoredKeys), the one request a scan sends on
// the handle's connection, goes over an in-process pipe to a stand-in that lists none
// (serveEmptyKeyList). Each watch of it delivers the end of the existing keys at once
// (heldStopWatch). So a scan of it ends complete, as a scan of an empty bucket does, and its
// retirement stops its watcher.
//
// That Stop is held. It stands for the delete of the scan's consumer, which returns when the
// server answers it, and it returns only once the case releases it (releaseStop). entered closes
// as the first Stop begins, and stopReturned reports whether one has returned. A watcher's updates
// close as its Stop returns, as nats.go closes a stopped watcher's once its subscription has
// ended, so the retirement's drain of them ends there too.
type heldStopBucket struct {
	kv   bus.KeyValue
	conn *natsgo.Conn

	entered   chan struct{}
	entering  sync.Once
	release   chan struct{}
	releasing sync.Once
	returned  atomic.Bool
	watchCtx  context.Context
}

// newHeldStopBucket is the empty bucket named bucket, made inside the bubble t runs in: its
// connection's goroutines and its stand-in's are the bubble's, and block on the bubble's own pipe,
// so none of them holds up a synctest.Wait. The case defers end.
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

// releaseStop lets every Stop of the bucket's watchers return, the one held now and any later.
func (b *heldStopBucket) releaseStop() { b.releasing.Do(func() { close(b.release) }) }

// stopReturned reports whether a Stop of the bucket's watchers has returned.
func (b *heldStopBucket) stopReturned() bool { return b.returned.Load() }

// end releases the Stop and closes the bucket's connection, which ends the connection's
// goroutines and the stand-in's.
func (b *heldStopBucket) end() {
	b.releaseStop()
	b.conn.Close()
}

// bucketNamed is the legacy side of a heldStopBucket's handle, of which a scan asks only the
// bucket's name. Any other call reaches the nil handle it embeds, and panics.
type bucketNamed struct {
	natsgo.KeyValue

	name string
}

func (b bucketNamed) Bucket() string { return b.name }

// emptyStreams is the jetstream context of a heldStopBucket's handle: the bucket's stream, which
// holds no message, and the connection to the stand-in.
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

// emptyStream is a stream that holds no message, created at registryClockStart.
type emptyStream struct {
	jetstream.Stream

	name string
}

func (s emptyStream) CachedInfo() *jetstream.StreamInfo {
	return &jetstream.StreamInfo{Config: jetstream.StreamConfig{Name: s.name}, Created: registryClockStart}
}

// heldStopWatch hands out a heldStopBucket's watchers.
type heldStopWatch struct {
	jetstream.KeyValue

	bucket *heldStopBucket
}

func (k heldStopWatch) Watch(ctx context.Context, _ string, _ ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	k.bucket.watchCtx = ctx
	updates := make(chan jetstream.KeyValueEntry, 1)
	// The end of the bucket's existing keys: it holds none.
	updates <- nil
	return &heldStopWatcher{bucket: k.bucket, updates: updates}, nil
}

// heldStopWatcher is a watcher heldStopWatch handed out, whose Stop the bucket holds.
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

// emptyKeyList is the stand-in a heldStopBucket's connection is made to (natsgo.InProcessServer):
// each connection is one end of a pipe whose other end serveEmptyKeyList serves.
type emptyKeyList struct {
	bucket string
	// purges receives each purge the stand-in takes without answering.
	purges chan<- struct{}
	answer func(string, []byte) []byte
}

func (s emptyKeyList) InProcessConn() (net.Conn, error) {
	client, server := net.Pipe()
	go serveEmptyKeyList(server, s.bucket, s.purges, s.answer)
	return client, nil
}

// serveEmptyKeyList speaks just enough of the NATS protocol to one client for a scan of the empty
// bucket named bucket: INFO, a PONG for every PING, and an answer to each request. A request for
// the list of the bucket's keys, the STREAM.INFO with a subjects filter that
// bus.KeyValue.StoredKeys sends, is answered as the stream's leader would answer it for a stream
// with no message: no subject. Any other request is answered with a JetStream error, so a pass
// that sends one fails where it sends it. It returns once the client closes its end.
func serveEmptyKeyList(conn net.Conn, bucket string, purges chan<- struct{}, respond func(string, []byte) []byte) {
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
	// subscriptions is each subject the client subscribed to, with the id it gave the
	// subscription.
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
			body := make([]byte, size+len("\r\n"))
			if _, err := io.ReadFull(lines, body); err != nil {
				return
			}
			if purges != nil && fields[1] == "$JS.API.STREAM.PURGE.KV_"+bucket {
				purges <- struct{}{}
				continue
			}
			if len(fields) != 4 {
				continue
			}
			reply := fields[2]
			sid, subscribed := replySubscription(subscriptions, reply)
			if !subscribed {
				continue
			}
			answer := []byte(refused)
			if respond != nil {
				answer = respond(fields[1], body[:size])
				if answer == nil {
					continue
				}
			} else if fields[1] == listing {
				answer = []byte(listed)
			}
			if _, err := fmt.Fprintf(conn, "MSG %s %s %d\r\n%s\r\n", reply, sid, len(answer), answer); err != nil {
				return
			}
		}
	}
}

// replySubscription is the id of the subscription in subscriptions that takes a message on reply:
// one on reply itself, or one whose last token is the wildcard *, as nats.go's one subscription for
// the answers to all its requests is.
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
