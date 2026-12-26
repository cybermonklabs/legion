//go:build natslive

package service_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const adapterByteLimit = 1 << 20

// TestOnceCapacityReturnsEveryWriteStoresInSourceOrder checks production source ordering,
// checkpoint and Batch bounds, and mailbox-fence cleanup while each destination refuses writes.
func TestOnceCapacityReturnsEveryWriteStoresInSourceOrder(t *testing.T) {
	t.Run("mailboxes", func(t *testing.T) {
		w := adapterWorld(t, fanouttest.Options{NotificationsMaxBytes: adapterByteLimit, MailboxesMaxBytes: adapterByteLimit})
		var logs logtest.Recorder
		opts := w.options("mailboxes-owner")
		opts.Settings.Batch, opts.CheckpointEvery, opts.AuthorityPassEvery = 4, 100*time.Millisecond, time.Hour
		opts.Logger = slog.New(&logs)
		r := w.run(t, 0, opts, nil)
		w.awaitOwned(t, r.Service, "the production service to own partition 0")
		a, b := w.sessionIn(t, "ses_order_a", 0), w.sessionIn(t, "ses_order_b", 0)
		w.register(t, a, ctxN(1), alpha)
		w.register(t, b, ctxN(1), alpha)
		w.awaitItems(t, "before the stream fills", a, ctxN(1), registration)
		w.awaitItems(t, "before the stream fills", b, ctxN(1), registration)
		w.fillMailboxes(t)
		first := w.directMail(t, a)
		w.register(t, a, ctxN(2))
		second, third := w.topic(t, alpha), w.directMail(t, b)
		wantA, wantB := []string{registration, copyOf(first), copyOf(second)}, []string{registration, copyOf(second), copyOf(third)}
		wantNew := []string{registration}
		var last uint64
		for range 9 {
			last = w.directMail(t, a)
			wantA, wantNew = append(wantA, copyOf(last)), append(wantNew, copyOf(last))
		}
		testwait.Until(t, "a refused copy or an incorrectly settled source", func() (int, bool) {
			n := fanouttest.RefusedWrites(logs.Records())
			return n, n > 0 || w.checkpoint(t, 0) >= first
		})
		adapterHeld(t, w, r, first, func() {
			w.requireItems(t, "while ENVOY_MAILBOXES refuses writes", a, ctxN(1), registration)
			w.requireItems(t, "while ENVOY_MAILBOXES refuses writes", b, ctxN(1), registration)
			w.requireItems(t, "while ENVOY_MAILBOXES refuses markers", a, ctxN(2))
		})
		w.purgeFiller(t)
		w.awaitCheckpoint(t, 0, last)
		w.requireItems(t, "once mailbox capacity returns", a, ctxN(1), wantA...)
		w.requireItems(t, "once mailbox capacity returns", b, ctxN(1), wantB...)
		w.requireItems(t, "once mailbox capacity returns", a, ctxN(2), wantNew...)
		for _, box := range [][2]string{{a, ctxN(1)}, {a, ctxN(2)}, {b, ctxN(1)}} {
			fanouttest.RequireMailboxPredecessors(t, w.messagesOn(t, native.MailboxStream, mailboxOf(t, box[0], box[1])))
		}
	})

	t.Run("notifications", func(t *testing.T) {
		w := adapterWorld(t, fanouttest.Options{NotificationsMaxBytes: adapterByteLimit, MailboxesMaxBytes: adapterByteLimit})
		var changed atomic.Bool
		cipher := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, req *http.Request) {
			if req.URL.Path != "/v1/project-repositories" {
				http.NotFound(out, req)
				return
			}
			repositories := []string{}
			if changed.Load() {
				repositories = append(repositories, "acme/widgets")
			}
			out.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(out).Encode(wire.ProjectRepositoriesResponse{Project: project, Repositories: repositories})
		}))
		t.Cleanup(cipher.Close)
		w.cipherURL = cipher.URL
		gate := newAdapterGate()
		passed := make(chan error, 1)
		opts := w.options("notifications-owner")
		opts.Settings.Batch, opts.CheckpointEvery, opts.AuthorityPassEvery = 4, 100*time.Millisecond, time.Hour
		opts.HoldHooks.Turn = func(ctx context.Context, _ uint32, p *scan.Partition) {
			if gate.turn(ctx) {
				passed <- p.Pass(ctx)
			}
		}
		r := w.run(t, 0, opts, nil)
		w.awaitOwned(t, r.Service, "the production service to own partition 0")
		sid := w.sessionIn(t, "ses_authority_order", 0)
		registered := w.register(t, sid, ctxN(1))
		w.awaitItems(t, "before the notification stream fills", sid, ctxN(1), registration)
		w.awaitCheckpoint(t, 0, registered)
		gate.hold(t)
		first := w.directMail(t, sid)
		w.register(t, sid, ctxN(2))
		want, wantNew := []string{registration, copyOf(first)}, []string{registration}
		var last uint64
		for range 11 {
			last = w.directMail(t, sid)
			want, wantNew = append(want, copyOf(last)), append(wantNew, copyOf(last))
		}
		adapterFillNotifications(t, w)
		changed.Store(true)
		gate.release()
		if err := testwait.Receive(t, "the authority change to be refused by the full stream", passed); err == nil {
			t.Fatal("the authority change stored while ENVOY_NOTIFICATIONS was full")
		}
		adapterHeld(t, w, r, first, func() {
			w.requireItems(t, "past the unstored authority change", sid, ctxN(1), registration)
			w.requireItems(t, "past the unstored authority change", sid, ctxN(2))
			if changes := w.messagesOn(t, bus.Stream, native.AuthorityRecordPrefix+">"); len(changes) != 0 {
				t.Fatalf("%d authority changes stored while ENVOY_NOTIFICATIONS was full", len(changes))
			}
		})
		fanouttest.LiftNotificationsByteLimit(t, w.ops)
		gate.pass.Store(true)
		w.awaitItems(t, "once the authority change can store", sid, ctxN(1), want...)
		w.awaitItems(t, "once the authority change can store", sid, ctxN(2), wantNew...)
		w.awaitCheckpoint(t, 0, last)
		if changes := w.messagesOn(t, bus.Stream, native.AuthorityRecordPrefix+">"); len(changes) == 0 {
			t.Fatal("the sources copied without the owed authority change storing")
		}
	})

	t.Run("takeover", func(t *testing.T) {
		options := fanouttest.Options{NotificationsMaxBytes: adapterByteLimit, MailboxesMaxBytes: adapterByteLimit, LivenessAge: time.Second}
		w := adapterWorld(t, options)
		opts := w.options("crashed-owner")
		opts.Settings.Batch, opts.CheckpointEvery, opts.AuthorityPassEvery = 4, 100*time.Millisecond, time.Hour
		opts.LivenessEvery = options.LivenessEvery()
		a := w.run(t, 0, opts, nil)
		w.awaitOwned(t, a.Service, "the crashed owner to own partition 0")
		sid := w.sessionIn(t, "ses_takeover_full", 0)
		registered := w.register(t, sid, ctxN(1))
		w.awaitItems(t, "before the crash", sid, ctxN(1), registration)
		w.awaitCheckpoint(t, 0, registered)
		a.crash(t)
		fence := native.MailboxFenceSubject(0)
		leftover, newest := fanouttest.StoreLeftover(t, w.ops.Leader(native.MailboxStream), w.ops.JetStream(native.MailboxStream), native.MailboxStream, fence)
		w.fillMailboxes(t)
		var sources []uint64
		want := []string{registration}
		for range 12 {
			seq := w.directMail(t, sid)
			sources, want = append(sources, seq), append(want, copyOf(seq))
		}
		held, release := make(chan struct{}), make(chan struct{})
		var releaseOnce, heldOnce sync.Once
		letGo := func() { releaseOnce.Do(func() { close(release) }) }
		defer letGo()
		var publishes *testnats.RecordedPublishes
		var logs logtest.Recorder
		opts.Settings.Holder, opts.Logger = "takeover-owner", slog.New(&logs)
		b := w.run(t, 1, opts, func(proxy *testnats.Proxy) {
			publishes = proxy.RecordPublishes(fence)
			proxy.RewriteAnswers("$JS.API.STREAM.MSG.DELETE."+native.MailboxStream, fmt.Sprintf(`{"seq":%d,`, leftover), func(answer testnats.Answer) testnats.Answer {
				heldOnce.Do(func() { close(held) })
				<-release
				return answer
			})
		})
		testwait.Until(t, "the leftover delete's answer or an out-of-order fence store", func() (string, bool) {
			select {
			case <-held:
				return "the delete answer is held", true
			default:
			}
			return fmt.Sprintf("%d fence publishes", len(publishes.Publishes())), len(publishes.Publishes()) > 0
		})
		if sent := publishes.Publishes(); len(sent) != 0 {
			t.Fatalf("the takeover attempted its mailbox-fence store before deleting the leftover; fence versions %v, publishes %+v", fanouttest.FenceVersions(t, w.ops.Leader(native.MailboxStream), native.MailboxStream, fence), sent)
		}
		if versions := fanouttest.FenceVersions(t, w.ops.Leader(native.MailboxStream), native.MailboxStream, fence); !slices.Equal(versions, []uint64{newest}) {
			t.Fatalf("while the delete answer is held, mailbox fence versions are %v, want only crashed version %d", versions, newest)
		}
		copyFence := fanouttest.LastOn(t, w.ops.Leader(bus.Stream), bus.Stream, native.CopyFenceSubject(0))
		if !strings.Contains(string(copyFence.Data), "takeover-owner") {
			t.Fatalf("the copy fence did not install before the mailbox delete: %s", copyFence.Data)
		}
		w.fillMailboxes(t)
		letGo()
		testwait.Until(t, "the takeover's mailbox-fence store to be refused for room", func() (bool, bool) {
			refused := slices.ContainsFunc(logs.Records(), func(record slog.Record) bool {
				return strings.Contains(record.Message, "fence install was refused for room")
			})
			return refused, refused
		})
		if got := b.Owned(); len(got) != 0 {
			t.Fatalf("the takeover activated while its mailbox-fence store was refused: %v", got)
		}
		adapterLiftMailboxes(t, w)
		testwait.Until(t, "the takeover to copy every source without a third fence version", func() ([]string, bool) {
			if versions := fanouttest.FenceVersions(t, w.ops.Leader(native.MailboxStream), native.MailboxStream, fence); len(versions) > 2 {
				t.Fatalf("the mailbox fence holds three versions: %v", versions)
			}
			got := w.items(t, sid, ctxN(1))
			return got, slices.Equal(got, want)
		})
		w.awaitCheckpoint(t, 0, sources[len(sources)-1])
		fanouttest.AwaitNewVersionAlone(t, w.ops.Leader(native.MailboxStream), fence, newest)
		fanouttest.RequireMailboxPredecessors(t, w.messagesOn(t, native.MailboxStream, mailboxOf(t, sid, ctxN(1))))
	})
}

// TestANearlyFullMailboxStreamStoresEachCopyThatFitsAtOnce checks that production admits a
// fitting copy on its first publish, with no soft-limit hold or counted refusal.
func TestANearlyFullMailboxStreamStoresEachCopyThatFitsAtOnce(t *testing.T) {
	w := adapterWorld(t, fanouttest.Options{MailboxesMaxBytes: adapterByteLimit})
	var logs logtest.Recorder
	opts := w.options("fits-owner")
	opts.Logger, opts.CheckpointEvery, opts.AuthorityPassEvery = slog.New(&logs), 100*time.Millisecond, time.Hour
	r := w.run(t, 0, opts, nil)
	w.awaitOwned(t, r.Service, "the production service to own partition 0")
	for w.topic(t, charlie) < 100 {
	}
	for range 10 {
		if _, err := w.writer.Publish(testnats.Context(t), fillerSubject(t), nil); err != nil {
			t.Fatalf("store the sequence-width filler: %v", err)
		}
	}
	bound, probe := fanouttest.RequestInfoBound(t, w.ops, native.MailboxStream, r.conn, mailboxOf(t, "ses_probe", ctxN(1)), natsgo.Header{"Probe": []string{"1"}})
	sid := w.sessionIn(t, "ses_fits", 0)
	w.register(t, sid, ctxN(1))
	w.awaitItems(t, "before filling the mailbox stream", sid, ctxN(1), registration)
	first := w.directMail(t, sid)
	w.awaitItems(t, "the first copy", sid, ctxN(1), registration, copyOf(first))
	before := fanouttest.MailboxRoom(t, w.ops)
	second := w.directMail(t, sid)
	w.awaitItems(t, "the second copy", sid, ctxN(1), registration, copyOf(first), copyOf(second))
	size := before - fanouttest.MailboxRoom(t, w.ops)
	w.awaitCheckpoint(t, 0, second)
	if slack := bound - probe; slack >= fanouttest.SmallestFiller(fillerSubject(t)) {
		t.Fatalf("request-info bound leaves %d bytes, enough for another filler message", slack)
	}
	fanouttest.FillMailboxesTo(t, w.ops, w.writer, fillerSubject(t), size+bound)
	publishes := r.proxy.RecordPublishes(mailboxOf(t, sid, ctxN(1)))
	began := time.Now()
	fits := w.directMail(t, sid)
	want := []string{registration, copyOf(first), copyOf(second), copyOf(fits)}
	copied := testwait.Holds(time.Second-time.Since(began), 10*time.Millisecond, func() bool { return slices.Equal(w.items(t, sid, ctxN(1)), want) })
	if !copied {
		t.Fatalf("the copy that fits was not stored within 1s on its first publish: items %v, publishes %+v", w.items(t, sid, ctxN(1)), publishes.Publishes())
	}
	if sent := publishes.Publishes(); len(sent) != 1 {
		t.Fatalf("the copy that fits took %d publishes, want its first publish alone: %+v", len(sent), sent)
	}
	if refused := fanouttest.RefusedWrites(logs.Records()); refused != 0 {
		t.Fatalf("the service counted %d refused copy writes although each copy fit", refused)
	}
	if room := fanouttest.MailboxRoom(t, w.ops); room != bound {
		t.Fatalf("the stored copy left %d bytes, want %d after its measured %d-byte copy", room, bound, size)
	}
	t.Logf("the fitting copy stored on its first publish in %s; size=%d request-info-bound=%d probe=%d", time.Since(began), size, bound, probe)
}

// TestAFullWindowCommitsAtOnceWhileTheStoreHasRoom checks that production commits a full Batch
// immediately rather than waiting for its longer checkpoint interval.
func TestAFullWindowCommitsAtOnceWhileTheStoreHasRoom(t *testing.T) {
	w := adapterWorld(t, fanouttest.Options{})
	opts := w.options("window-owner")
	opts.Settings.Batch, opts.CheckpointEvery, opts.AuthorityPassEvery = 4, 10*time.Second, time.Hour
	r := w.run(t, 0, opts, nil)
	w.awaitOwned(t, r.Service, "the production service to own partition 0")
	sid := w.sessionIn(t, "ses_window_commit", 0)
	registered := w.register(t, sid, ctxN(1))
	for range 4 {
		w.topic(t, charlie)
	}
	w.awaitItems(t, "the registration before the measured sources", sid, ctxN(1), registration)
	w.awaitCheckpoint(t, 0, registered)
	began := time.Now()
	want := []string{registration}
	for range 100 {
		want = append(want, copyOf(w.directMail(t, sid)))
	}
	copied := testwait.Holds(5*time.Second-time.Since(began), 10*time.Millisecond, func() bool {
		if maximum := r.Counts().MaxAboveCheckpoint[0]; maximum > 4 {
			t.Fatalf("the production service held %d decided sources above its committed checkpoint, want at most Batch=4", maximum)
		}
		return slices.Equal(w.items(t, sid, ctxN(1)), want)
	})
	elapsed, counts := time.Since(began), r.Counts()
	t.Logf("100 sources copied=%v in %s with CheckpointEvery=10s; maxima=%+v", copied, elapsed, counts.Maxima)
	if !copied || elapsed >= 5*time.Second {
		t.Fatalf("100 sources did not copy within 5s while the store had room: copied %d, elapsed %s", len(w.items(t, sid, ctxN(1)))-1, elapsed)
	}
	if maximum := counts.MaxAboveCheckpoint[0]; maximum != 4 {
		t.Fatalf("the largest decided window above the checkpoint was %d, want Batch=4", maximum)
	}
}

func adapterWorld(t *testing.T, options fanouttest.Options) *holdWorld {
	t.Helper()
	options.StoreRoom = fanouttest.ReplicaLossStoreRoom
	w := startHoldWorld(t, 1, options)
	fanouttest.RequireStoresInMemory(t, w.rig)
	return w
}

func adapterHeld(t *testing.T, w *holdWorld, r *holdReplica, first uint64, require func()) {
	t.Helper()
	consumer, err := w.ops.JetStream(bus.Stream).Consumer(testnats.Context(t), bus.Stream, scan.Durable(0))
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(500 * time.Millisecond)
	reads, maximum := 0, 0
	testwait.Until(t, "the full store to preserve the checkpoint and Batch bounds through five checkpoint intervals", func() (string, bool) {
		info, err := consumer.Info(testnats.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		reads++
		maximum = max(maximum, info.NumAckPending)
		if info.NumAckPending > 4 {
			t.Fatalf("scan.Durable(0) has NumAckPending=%d while writes are refused, want at most Batch=4", info.NumAckPending)
		}
		if checkpoint := w.checkpoint(t, 0); checkpoint >= first {
			t.Fatalf("the checkpoint reached %d while the first unsettled source is %d", checkpoint, first)
		}
		if n := r.Counts().MaxAboveCheckpoint[0]; n > 4 {
			t.Fatalf("the partition held %d decided sources above its committed checkpoint while writes were refused, want at most Batch=4", n)
		}
		require()
		return fmt.Sprintf("%d reads, maximum ack-pending %d", reads, maximum), !time.Now().Before(until)
	})
	t.Logf("the full store held its source order and checkpoint across %d durable reads; maximum NumAckPending=%d", reads, maximum)
}

func adapterFillNotifications(t *testing.T, w *holdWorld) {
	t.Helper()
	for _, size := range []int{1 << 10, 64, 1} {
		for {
			_, err := w.writer.Publish(testnats.Context(t), adapterNotificationFiller(), make([]byte, size))
			if err == nil {
				continue
			}
			if !strings.Contains(err.Error(), "maximum bytes exceeded") {
				t.Fatalf("fill ENVOY_NOTIFICATIONS: %v", err)
			}
			break
		}
	}
}

func adapterNotificationFiller() string { return "notifications.team.adapter_filler" }

func adapterLiftMailboxes(t *testing.T, w *holdWorld) {
	t.Helper()
	stream, err := w.ops.JetStream(native.MailboxStream).Stream(testnats.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	info, err := stream.Info(testnats.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	config := info.Config
	config.MaxBytes *= 2
	if _, err := w.ops.JetStream(native.MailboxStream).UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
}

type adapterGate struct {
	mu      sync.Mutex
	blocked chan struct{}
	arrived chan struct{}
	pass    atomic.Bool
}

func newAdapterGate() *adapterGate { return &adapterGate{} }

func (g *adapterGate) hold(t *testing.T) {
	t.Helper()
	g.mu.Lock()
	g.blocked, g.arrived = make(chan struct{}), make(chan struct{}, 1)
	arrived := g.arrived
	g.mu.Unlock()
	t.Cleanup(g.release)
	testwait.Receive(t, "the service's owner to wait before deciding another source", arrived)
}

func (g *adapterGate) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.blocked != nil {
		close(g.blocked)
		g.blocked = nil
	}
}

func (g *adapterGate) turn(ctx context.Context) bool {
	g.mu.Lock()
	blocked, arrived := g.blocked, g.arrived
	g.mu.Unlock()
	if blocked == nil {
		return g.pass.Swap(false)
	}
	select {
	case arrived <- struct{}{}:
	default:
	}
	select {
	case <-blocked:
		return true
	case <-ctx.Done():
		return false
	}
}
