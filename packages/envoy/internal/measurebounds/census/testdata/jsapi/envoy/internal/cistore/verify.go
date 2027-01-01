// Package cistore holds a site with the import path, function and callee of a site that the
// census's own jsapi-exceptions.txt names: Envoy's Store.preparePublication, a key-value write.
package cistore

import "github.com/cybermonklabs/legion/packages/envoy/internal/bus"

type Store struct {
	KV bus.KeyValue
}

func Run(s *Store) {
	_ = s.preparePublication("key")
}

// preparePublication calls the bus's CreateWithin: a site, which writes no line.
func (s *Store) preparePublication(key string) error {
	return s.KV.CreateWithin(key)
}
