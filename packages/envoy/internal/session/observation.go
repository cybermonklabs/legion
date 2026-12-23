package session

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// CensusKeyPrefix begins every key the absence census (internal/census) keeps in the
// known-session bucket. No session id holds a dot (bus.SessionConsumerName), so no session's
// record can take one of these keys.
const CensusKeyPrefix = "census."

// CensusRow is one census value as the known-session watcher delivered it, with its stored time.
type CensusRow struct {
	Value   []byte
	Written time.Time
}

// Registration is what the census reads of one cached session record.
type Registration struct {
	AdmissionToken       string
	MachineID            string
	UpdatedAt, WrittenAt int64
}

func (r *SessionRegistry) Observe(ctx context.Context, bound time.Duration) (kvwatch.Observation, error) {
	if r == nil {
		return kvwatch.Observation{}, nil
	}
	return r.watcher.Observe(ctx, bound)
}

func (s *KnownSessions) Observe(ctx context.Context, bound time.Duration) (kvwatch.Observation, error) {
	return s.watch().Observe(ctx, bound)
}

// CopyRegistrations includes every completed cached registration, even an unresponsive one's.
// Admission age is measured against the census's observed clock, not this process's wall clock.
func (r *SessionRegistry) CopyRegistrations(into map[string]Registration) {
	clear(into)
	if r == nil {
		return
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for id, row := range r.cache.All() {
		if row.entry.registrationPlaceholder() {
			continue
		}
		into[id] = registrationOf(row.entry)
	}
}

// CachedRegistration reads a completed cached registration, including one past its live
// deadline, as CopyRegistrations does.
func (r *SessionRegistry) CachedRegistration(sessionID string) (Registration, bool) {
	if r == nil {
		return Registration{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	row, ok := r.cache.Get(sessionID)
	if !ok || row.entry.registrationPlaceholder() {
		return Registration{}, false
	}
	return registrationOf(row.entry), true
}

func registrationOf(entry SessionEntry) Registration {
	return Registration{AdmissionToken: entry.AdmissionToken, MachineID: entry.MachineID, UpdatedAt: entry.UpdatedAt, WrittenAt: entry.WrittenAt}
}

// EachKnown visits logical records within the retention, not their chunks and not census rows,
// with the time each was last written, under the cache's read lock. visit must not block or call
// back into the store.
func (s *KnownSessions) EachKnown(visit func(sessionID string, lastSeen time.Time)) {
	if s == nil {
		return
	}
	cutoff := s.cutoff()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for key, row := range s.records.All() {
		if row.LastSeen >= cutoff {
			visit(key, time.UnixMilli(row.LastSeen))
		}
	}
}

// EachCensusRow visits the census rows the watcher holds, under the cache's read lock.
func (s *KnownSessions) EachCensusRow(visit func(key string, row CensusRow)) {
	if s == nil {
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for key, row := range s.census.All() {
		visit(key, row)
	}
}

// Bucket is the handle the store's watcher reads through, false while the bucket is not open.
func (s *KnownSessions) Bucket() (bus.KeyValue, bool) {
	watcher := s.watch()
	if watcher == nil {
		return bus.KeyValue{}, false
	}
	return watcher.KV(), true
}
