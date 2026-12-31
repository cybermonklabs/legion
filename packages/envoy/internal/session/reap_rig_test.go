package session

import (
	"sync/atomic"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

type reapKnownWrites struct {
	nats.KeyValue
	sent, stored, lost atomic.Int64
	beforeHead         func() error
	loseHead           atomic.Bool
}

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

type reapEntryDelete struct {
	nats.KeyValue
	before func()
	calls  atomic.Int64
}

func (p *reapEntryDelete) wrap(kv bus.KeyValue) bus.KeyValue {
	p.KeyValue = kv.Legacy()
	return bus.NewKeyValue(p, watchHandleFor(p, kv.WatchHandle()), kv.Streams())
}
func (p *reapEntryDelete) Delete(key string, opts ...nats.DeleteOpt) error {
	p.reached()
	return p.KeyValue.Delete(key, opts...)
}

func (p *reapEntryDelete) reached() {
	p.calls.Add(1)
	if p.before != nil {
		p.before()
	}
}
