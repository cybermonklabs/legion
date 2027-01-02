//go:build testhooks

package session

import (
	"cmp"
	"context"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
)

type knownHooks struct {
	openings func(nats.JetStreamContext) nats.JetStreamContext
	repairs  func(error)
}

func (h knownHooks) opening(js nats.JetStreamContext) nats.JetStreamContext {
	if h.openings == nil {
		return js
	}
	return h.openings(js)
}

func (h knownHooks) repairEnded(err error) {
	if h.repairs != nil {
		h.repairs(err)
	}
}

func WithKnownSessionRepairs(report func(error)) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.repairs = report }
}

type registrationWriteFault struct {
	installed atomic.Pointer[func(ctx context.Context, sessionID string, value []byte) error]
}

func (f *registrationWriteFault) aroundWrite(admission *Admission, sessionID string, write recordWrite) recordWrite {
	return func(ctx context.Context, kv bus.KeyValue, value []byte) (uint64, error) {
		if fault := f.installed.Load(); admission != nil && fault != nil {
			if err := (*fault)(ctx, sessionID, value); err != nil {
				return 0, err
			}
		}
		return write(ctx, kv, value)
	}
}

func (s *KnownSessions) SetRegistrationWriteFault(fault func(ctx context.Context, sessionID string, value []byte) error) {
	if fault == nil {
		s.writeFault.installed.Store(nil)
		return
	}
	s.writeFault.installed.Store(&fault)
}

type storedByWriterResult struct {
	entry   SessionEntry
	written bool
	err     error
}

type storedByWriterSeam struct {
	overrides atomic.Pointer[map[string]storedByWriterResult]
}

func (s *storedByWriterSeam) afterLeaderRead(sessionID string, stored SessionEntry, found bool, err error) (SessionEntry, bool, error) {
	if res, ok := s.lookup(sessionID); ok {
		return res.entry, res.written, res.err
	}
	return stored, found, err
}

func (s *storedByWriterSeam) aroundStoredByWriter(sessionID string, read storedByWriterRead) storedByWriterRead {
	if res, ok := s.lookup(sessionID); ok {
		return func(context.Context, string) (SessionEntry, bool, error) { return res.entry, res.written, res.err }
	}
	return read
}

func (s *storedByWriterSeam) lookup(sessionID string) (storedByWriterResult, bool) {
	installed := s.overrides.Load()
	if installed == nil {
		return storedByWriterResult{}, false
	}
	res, ok := (*installed)[sessionID]
	return res, ok
}

func (s *storedByWriterSeam) set(sessionID string, res *storedByWriterResult) {
	for {
		current := s.overrides.Load()
		next := map[string]storedByWriterResult{}
		if current != nil {
			for key, value := range *current {
				next[key] = value
			}
		}
		if res == nil {
			delete(next, sessionID)
		} else {
			next[sessionID] = *res
		}
		if s.overrides.CompareAndSwap(current, &next) {
			return
		}
	}
}

func (r *SessionRegistry) SetStoredByWriterSeamForTest(sessionID string, entry SessionEntry, written bool, err error) (restore func()) {
	r.leaderSeam.set(sessionID, &storedByWriterResult{entry: entry, written: written, err: err})
	return func() { r.leaderSeam.set(sessionID, nil) }
}

type seenRecordBound struct{ set time.Duration }

func (b seenRecordBound) aroundBudget(budget time.Duration) time.Duration {
	return cmp.Or(b.set, budget)
}
