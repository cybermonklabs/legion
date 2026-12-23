package kvwatchtest

import (
	"context"
	"sync"

	"github.com/nats-io/nats.go/jetstream"
)

type WindowWatch struct {
	jetstream.KeyValue
	made, released, through            chan struct{}
	madeOnce, releaseOnce, throughOnce sync.Once
}

func NewWindowWatch(kv jetstream.KeyValue) *WindowWatch {
	return &WindowWatch{
		KeyValue: kv,
		made:     make(chan struct{}),
		released: make(chan struct{}),
		through:  make(chan struct{}),
	}
}

func (k *WindowWatch) Made() <-chan struct{} { return k.made }

func (k *WindowWatch) Release() { k.releaseOnce.Do(func() { close(k.released) }) }

func (k *WindowWatch) LetThrough() {
	k.Release()
	k.throughOnce.Do(func() { close(k.through) })
}

func (k *WindowWatch) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	return k.hold(ctx, watcher)
}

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

type forwardedKeyWatcher struct {
	jetstream.KeyWatcher
	updates chan jetstream.KeyValueEntry
}

func (w *forwardedKeyWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }
