//go:build testhooks

package session

import (
	"context"
	"sync/atomic"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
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

func (f *registrationWriteFault) met(ctx context.Context, admission *Admission, sessionID string, value []byte) error {
	if fault := f.installed.Load(); admission != nil && fault != nil {
		return (*fault)(ctx, sessionID, value)
	}
	return nil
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

func (s *storedByWriterSeam) readForClear(ctx context.Context, kv bus.KeyValue, sessionID string) (SessionEntry, uint64, bool, error) {
	stored, read, found, err := readEntryFromLeader(ctx, kv, sessionID)
	if res, ok := s.lookup(sessionID); ok {
		return res.entry, read.Revision, res.written, res.err
	}
	return stored, read.Revision, found, err
}

func (s *storedByWriterSeam) storedByWriter(ctx context.Context, r *SessionRegistry, sessionID string) (SessionEntry, bool, error) {
	if res, ok := s.lookup(sessionID); ok {
		return res.entry, res.written, res.err
	}
	return r.readStoredByWriter(ctx, sessionID)
}

func (s *storedByWriterSeam) storedListedByWriter(ctx context.Context, r *SessionRegistry, sessionID string) (SessionEntry, bool, error) {
	if res, ok := s.lookup(sessionID); ok {
		return res.entry, res.written, res.err
	}
	return r.readStoredListedByWriter(ctx, sessionID)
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
