package session

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

const CensusKeyPrefix = "census."

type CensusRow struct {
	Value   []byte
	Written time.Time
}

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

func (s *KnownSessions) Bucket() (bus.KeyValue, bool) {
	watcher := s.watch()
	if watcher == nil {
		return bus.KeyValue{}, false
	}
	return watcher.KV(), true
}
