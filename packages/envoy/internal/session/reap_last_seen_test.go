package session

import (
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// reapKnownWrites observes each bucket operation independently of the counter handed to the
// reaper, through the legacy handle and its jetstream twin alike. A lost answer is injected only
// after the real bucket committed the head.
type reapKnownWrites struct {
	nats.KeyValue
	sent, stored, lost atomic.Int64
	beforeHead         func() error
	loseHead           atomic.Bool
}

// wrap installs p over kv: over its legacy handle, and as its jetstream twin (reapKnownWritesJS)
// over the jetstream handle a write under its caller's context goes through (watchHandleFor).
func (p *reapKnownWrites) wrap(kv bus.KeyValue) bus.KeyValue {
	p.KeyValue = kv.Legacy()
	return bus.NewKeyValue(p, watchHandleFor(p, kv.WatchHandle()), kv.Streams())
}
func (p *reapKnownWrites) Create(key string, value []byte) (uint64, error) {
	return p.write(key, func() (uint64, error) { return p.KeyValue.Create(key, value) })
}
func (p *reapKnownWrites) Update(key string, value []byte, revision uint64) (uint64, error) {
	return p.write(key, func() (uint64, error) { return p.KeyValue.Update(key, value, revision) })
}
func (p *reapKnownWrites) Put(key string, value []byte) (uint64, error) {
	return p.write(key, func() (uint64, error) { return p.KeyValue.Put(key, value) })
}
func (p *reapKnownWrites) Delete(key string, opts ...nats.DeleteOpt) error {
	_, err := p.write(key, func() (uint64, error) { return 0, p.KeyValue.Delete(key, opts...) })
	return err
}
func (p *reapKnownWrites) write(key string, call func() (uint64, error)) (uint64, error) {
	p.sent.Add(1)
	if key == "ses_reap_heartbeat" && p.beforeHead != nil {
		if err := p.beforeHead(); err != nil {
			return 0, err
		}
	}
	revision, err := call()
	if err == nil {
		p.stored.Add(1)
		if key == "ses_reap_heartbeat" && p.loseHead.CompareAndSwap(true, false) {
			p.lost.Add(1)
			return 0, nats.ErrTimeout
		}
	}
	return revision, err
}

// reapEntryDelete reads the known record at the moment a delete is sent, through the legacy handle
// or its jetstream twin, and can store a newer registration through the unwrapped handle before
// forwarding the fenced delete.
type reapEntryDelete struct {
	nats.KeyValue
	before func()
	calls  atomic.Int64
}

// wrap installs p over kv: over its legacy handle, and as its jetstream twin (reapEntryDeleteJS)
// over the jetstream handle a delete under its caller's context goes through (watchHandleFor).
func (p *reapEntryDelete) wrap(kv bus.KeyValue) bus.KeyValue {
	p.KeyValue = kv.Legacy()
	return bus.NewKeyValue(p, watchHandleFor(p, kv.WatchHandle()), kv.Streams())
}
func (p *reapEntryDelete) Delete(key string, opts ...nats.DeleteOpt) error {
	p.reached()
	return p.KeyValue.Delete(key, opts...)
}

// reached counts a delete about to be sent through this handle or its jetstream twin, and runs
// before ahead of it.
func (p *reapEntryDelete) reached() {
	p.calls.Add(1)
	if p.before != nil {
		p.before()
	}
}

type reapHeartbeatRig struct {
	client             *bus.Client
	registry           *SessionRegistry
	known              *KnownSessions
	stamp              *clocktest.Fake
	knownWrites        *reapKnownWrites
	deletes            *reapEntryDelete
	knownRows, entries nats.KeyValue
	met                *metrics.Registry
	counter            *metrics.Counter
	logs               *lockedWriter
	heartbeat          int64
}

func (r *reapHeartbeatRig) reap(t *testing.T) int {
	t.Helper()
	return r.registry.ReapSessions(testwait.Context(t), SessionReaper{Known: r.known, KnownWrites: r.counter})
}
func (r *reapHeartbeatRig) record(t *testing.T) KnownSession {
	t.Helper()
	kv, err := bus.WrapKeyValue(r.client.Conn, r.knownRows)
	if err != nil {
		t.Fatal(err)
	}
	head, err := kv.Get("ses_reap_heartbeat")
	if err != nil {
		t.Fatal(err)
	}
	value, _, _, err := kvchunk.Read(testwait.Context(t), kv, head.Key(), head.Value(), head.Revision())
	if err != nil {
		t.Fatal(err)
	}
	var record KnownSession
	if err := json.Unmarshal(value, &record); err != nil {
		t.Fatal(err)
	}
	return record
}
func (r *reapHeartbeatRig) knownSequence(t *testing.T) uint64 {
	t.Helper()
	info, err := r.client.JS().StreamInfo("KV_" + bus.KnownSessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	return info.State.LastSeq
}
func (r *reapHeartbeatRig) requireHeartbeat(t *testing.T, want int64) {
	t.Helper()
	if got := r.record(t).LastSeen; got != want {
		t.Errorf("reaped known record last_seen = %d, want the judged entry's heartbeat %d", got, want)
	}
}

func counterReapTopics(chunked bool) []string {
	if chunked {
		return kvchunktest.Topics("reap", 4000)
	}
	return []string{"notifications.team.reap"}
}
