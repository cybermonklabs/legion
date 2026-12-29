// Package store holds the calls of interfaces whose one implementation is a bus request helper.
package store

import (
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

func Run(kv bus.KeyValue) {
	_ = read(kv, "key")
	_ = write(kv, "key")
	_ = readDirect(kv, "key")
}

// getter's one implementation is bus.KeyValue's Get, whose body makes an API request.
type getter interface {
	Get(key string) error
}

// read is a site, through the interface, that writes its line.
func read(g getter, key string) error {
	err := g.Get(key)
	eventline.APIError("read", "STREAM.INFO", err)
	return err
}

// putter's one implementation is bus.KeyValue's Put, whose request's site is in the bus.
type putter interface {
	Put(key string) error
}

// write is no site.
func write(p putter, key string) error {
	return p.Put(key)
}

// readDirect calls the helper itself: a site, which writes no line.
func readDirect(kv bus.KeyValue, key string) error {
	return kv.Get(key)
}

// stop calls the bus watcher's Stop, whose body deletes the watch's consumer: a site, which writes
// its line.
func stop(w *bus.KeyWatcher) error {
	err := w.Stop()
	eventline.APIError("stop", "CONSUMER.DELETE", err)
	return err
}
