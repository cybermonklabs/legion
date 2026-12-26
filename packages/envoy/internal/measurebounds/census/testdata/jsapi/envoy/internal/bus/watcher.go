package bus

import "github.com/nats-io/nats.go/jetstream"

// KeyWatcher stands in for the bus's own watcher, whose Stop is a request helper that stops the
// jetstream package's watcher, so its own call of that Stop is no site and each call of it is one.
type KeyWatcher struct {
	jetstream.KeyWatcher
}

func (w *KeyWatcher) Stop() error {
	return w.KeyWatcher.Stop()
}
