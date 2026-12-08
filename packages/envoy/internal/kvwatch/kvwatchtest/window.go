package kvwatchtest

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logtest"
)

// WindowWatch is a bucket's jetstream handle (bus.KeyValue.WatchHandle) that holds a KV watcher's
// read in its window: after the read's watch has made its consumer and before the read begins. A
// test makes a watcher on it (bus.NewKeyValue(kv.Legacy(), window, kv.Streams())), waits for Made,
// writes in the window, and lets the read begin (Release).
//
// Every watch made through it is made on the server first, so its ordered consumer exists there
// with what was pending then, and is then held until Release, before it returns to the watcher.
// Once released, a watch hands over its updates up to its scan's end (the nil entry) and holds
// every later one until LetThrough. It holds the two watches a bus.KeyValue makes on its handle:
// Watch, which serves bus.KeyValue.WatchKeys, read by a kvwatch watcher of every key and by one
// whose holder writes no key of its bucket (kvwatch.WithoutWrites); and WatchFiltered, which serves
// bus.KeyValue.WatchFilteredKeys, kvwatch.ScanFilteredKeys and bus.KeyValue.WatchKeysAndBarrier,
// read by a kvwatch watcher of some of the bucket's keys (kvwatch.WithKeys). Every other call,
// WatchAll among them, goes to the handle it wraps as it is.
type WindowWatch struct {
	jetstream.KeyValue
	made, released, through            chan struct{}
	madeOnce, releaseOnce, throughOnce sync.Once
	barrier, passBarrier               chan struct{}
	barrierOnce, passBarrierOnce       sync.Once
}

// NewWindowWatch is a WindowWatch over kv, a bucket's jetstream handle, that holds every watch made
// through it until Release and every update after a scan's end until LetThrough.
func NewWindowWatch(kv jetstream.KeyValue) *WindowWatch {
	return &WindowWatch{
		KeyValue: kv,
		made:     make(chan struct{}),
		released: make(chan struct{}),
		through:  make(chan struct{}),
	}
}

// NewBarrierWindowWatch is a WindowWatch that also hands over post-scan deliveries through the
// first barrier. It holds that barrier before delivery until PassBarrier, and every delivery
// after it until LetThrough. A test waits on Barrier, writes after the barrier was stored, then
// calls PassBarrier: only the read's leader verification can apply those later writes.
func NewBarrierWindowWatch(kv jetstream.KeyValue) *WindowWatch {
	k := NewWindowWatch(kv)
	k.barrier = make(chan struct{})
	k.passBarrier = make(chan struct{})
	return k
}

// Barrier is closed when a post-scan barrier has reached the forwarding goroutine, before that
// barrier is delivered to the watcher. Only NewBarrierWindowWatch provides it.
func (k *WindowWatch) Barrier() <-chan struct{} { return k.barrier }

// PassBarrier lets the held barrier reach the watcher, leaving every later delivery held.
func (k *WindowWatch) PassBarrier() {
	k.passBarrierOnce.Do(func() { close(k.passBarrier) })
}

// Made is closed once the first watch made through the handle has made its consumer: the read
// that watch begins is in its window from then until Release.
func (k *WindowWatch) Made() <-chan struct{} { return k.made }

// Release lets every watch the handle holds, and every later one, return to its watcher, which
// begins its read.
func (k *WindowWatch) Release() { k.releaseOnce.Do(func() { close(k.released) }) }

// LetThrough releases every watch still held (Release) and hands over every update held after a
// scan's end, and every later one. A test's cleanup calls it before the cleanup that stops or ends
// the watcher, so a stop waits on no watch and no delivery the handle holds.
func (k *WindowWatch) LetThrough() {
	k.Release()
	k.throughOnce.Do(func() { close(k.through) })
}

// Watch is the handle's Watch, held in the read's window (WindowWatch).
func (k *WindowWatch) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	return k.hold(ctx, watcher)
}

// WatchFiltered is the handle's WatchFiltered, held in the read's window (WindowWatch).
func (k *WindowWatch) WatchFiltered(ctx context.Context, keys []string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := k.KeyValue.WatchFiltered(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	return k.hold(ctx, watcher)
}

// hold holds watcher, a watch whose consumer the server has made, until Release, and returns it
// with its updates forwarded: those up to its scan's end at once, every later one only after
// LetThrough, except the deliveries through a barrier NewBarrierWindowWatch lets pass. ctx is the
// watch's own, whose end ends its subscription, so forwarding ends with it.
func (k *WindowWatch) hold(ctx context.Context, watcher jetstream.KeyWatcher) (jetstream.KeyWatcher, error) {
	k.madeOnce.Do(func() { close(k.made) })
	select {
	case <-k.released:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	updates := make(chan jetstream.KeyValueEntry)
	go func() {
		defer close(updates)
		ended := false
		passedBarrier := false
		for entry := range watcher.Updates() {
			if ended {
				if k.barrier != nil && !passedBarrier {
					if entry != nil && entry.Key() == bus.BarrierKey {
						k.barrierOnce.Do(func() { close(k.barrier) })
						select {
						case <-k.passBarrier:
						case <-k.through:
						case <-ctx.Done():
							return
						}
						passedBarrier = true
					}
				} else {
					select {
					case <-k.through:
					case <-ctx.Done():
						return
					}
				}
			}
			select {
			case updates <- entry:
			case <-ctx.Done():
				return
			}
			ended = ended || entry == nil
		}
	}()
	return &forwardedKeyWatcher{KeyWatcher: watcher, updates: updates}, nil
}

// forwardedKeyWatcher is a watcher whose updates are another channel's: the ones hold forwards.
type forwardedKeyWatcher struct {
	jetstream.KeyWatcher
	updates chan jetstream.KeyValueEntry
}

// Updates is the channel hold forwards the watcher's updates on.
func (w *forwardedKeyWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

// settleFailure is what the WARN a watcher logs for a read that could not read its bucket past
// its barrier says after the watcher's name (kvwatch's settleFailed), and what the WARN of a failed
// re-read of such a read names as its cause.
const settleFailure = "could not read its bucket past a barrier"

// RequireNoSettleFailure fails t once records, the log of a watcher the test made
// (kvwatch.WithLogger), holds a WARN that says a read could not read its bucket past a barrier:
// that read removes nothing, completes nothing and is read again, so no wait for its completion
// ends on it. A watcher whose holder writes no key of its bucket (kvwatch.WithoutWrites) logs the
// same line for a read whose key list or leader reads failed. what names the read, as the
// failure says it ("the relay's read"). A wait for a read held in its window to complete calls it
// at each reading, so the row fails naming that line rather than at the test binary's deadline.
func RequireNoSettleFailure(t testing.TB, records *logtest.Recorder, what string) {
	t.Helper()
	for _, record := range records.Records() {
		if record.Level != slog.LevelWarn || !strings.Contains(record.Message, settleFailure) {
			continue
		}
		var cause string
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "error" {
				cause = attr.Value.String()
			}
			return true
		})
		t.Fatalf("%s did not complete: its watcher logged %q (%s), so it removes nothing and is read again", what, record.Message, cause)
	}
}

// RequireNoEviction fails t for each WARN record in records holding key, revision and error
// attributes: the shape a kvwatch cache logs when its Apply evicts a malformed record.
// A test whose records are valid defers this check, so it reports every eviction, including one
// followed by a successful reapplication. what names the read, as the failure says it
// ("the relay's read").
func RequireNoEviction(t testing.TB, records *logtest.Recorder, what string) {
	t.Helper()
	for _, record := range records.Records() {
		if record.Level != slog.LevelWarn {
			continue
		}
		var key, cause string
		var revision uint64
		var hasKey, hasRevision, hasError bool
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "key":
				key, hasKey = attr.Value.String(), true
			case "revision":
				revision, hasRevision = attr.Value.Uint64(), true
			case "error":
				cause, hasError = attr.Value.String(), true
			}
			return true
		})
		if hasKey && hasRevision && hasError {
			t.Errorf("%s evicted a malformed record at %s revision %d: %s", what, key, revision, cause)
		}
	}
}
