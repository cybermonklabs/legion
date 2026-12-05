package legionagents

import (
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

// RoleToken is the claim token of the agent named agent on issue under the Legion project token
// project, legion-<legion_project>-<issue lower-cased>-<agent>: the role token every entry of that
// agent's sessions carries, which the tests build their entries with. The agent's name is the role
// of its first step.
func RoleToken(project, issue, agent string) string {
	return "legion-" + project + "-" + strings.ToLower(issue) + "-" + agent
}

// WrapBucket replaces the store's bucket handle with the one wrap builds over it, so a test can
// hold or fail a call NATS would answer: two writes that both read before either claims, or a
// write that ends partway.
func (s *Store) WrapBucket(wrap func(nats.KeyValue) nats.KeyValue) {
	s.kvMu.Lock()
	defer s.kvMu.Unlock()
	s.kv = bus.NewKeyValue(wrap(s.kv.Legacy()), s.kv.WatchHandle(), s.kv.Streams())
}

// WrapWatch replaces the handle a listing's watch is built on with the one wrap builds over it, so
// a test can stall a scan NATS would answer: a watch that delivers no key and no
// end-of-existing-keys marker.
func (s *Store) WrapWatch(wrap func(jetstream.KeyValue) jetstream.KeyValue) {
	s.kvMu.Lock()
	defer s.kvMu.Unlock()
	s.kv = bus.NewKeyValue(s.kv.Legacy(), wrap(s.kv.WatchHandle()), s.kv.Streams())
}
