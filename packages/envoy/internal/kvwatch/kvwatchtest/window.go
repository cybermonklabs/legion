package kvwatchtest

import (
	"context"
	"sync"

	"github.com/nats-io/nats.go/jetstream"
)

// WindowWatch is a bucket's jetstream handle (bus.KeyValue.WatchHandle) that holds a KV watcher's
// read in its window: after the read's watch has made its consumer and before the read begins. A
// test makes a watcher on it (bus.NewKeyValue(kv.Legacy(), window, kv.Streams())), waits for Made,
// writes in the window, and lets the read begin (Release).
//
// Every watch made through it is made on the server first, so its ordered consumer exists there
// with what was pending then, and is then held until Release, before it returns to the watcher.
// Once released, a watch hands over its updates up to its scan's end (the nil entry) and holds
// every later one until LetThrough: a record stored in the window is one of those, so a read that
// completed at its scan's end would follow its bucket without it. It holds the two watches a
// bus.KeyValue makes on its handle: Watch, which serves bus.KeyValue.WatchKeys, read by a kvwatch
// watcher of every key; and WatchFiltered, which serves bus.KeyValue.WatchFilteredKeys and
// kvwatch.ScanFilteredKeys, read by a kvwatch watcher of some of the bucket's keys
// (kvwatch.WithKeys). Every other call, WatchAll among them, goes to the handle it wraps as it is.
type WindowWatch struct {
	jetstream.KeyValue
	made, released, through            chan struct{}
	madeOnce, releaseOnce, throughOnce sync.Once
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
// LetThrough. ctx is the watch's own, whose end ends its subscription, so forwarding ends with it.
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
		for entry := range watcher.Updates() {
			if ended {
				select {
				case <-k.through:
				case <-ctx.Done():
					return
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
