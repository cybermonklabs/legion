package leasetest

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

// PresenceExpiry is the configured presence expiry at which a record is gone.
const PresenceExpiry = time.Hour

type presenceKey struct{ session, instance string }

// Presence is a fake presence store. Each session's empty-id presence is a record of its own, apart
// from each non-empty process's, and a record is gone once PresenceExpiry has passed since its
// canonical server-stored time, by the bubble's clock.
type Presence struct {
	mu      sync.Mutex
	records map[presenceKey]time.Time
}

// NewPresence returns a presence store with no record.
func NewPresence() *Presence { return &Presence{records: map[presenceKey]time.Time{}} }

// Heartbeat stores the record of one process of session, with storedAt as its canonical
// server-stored time; an empty clientInstanceID is the session's empty-id presence.
func (p *Presence) Heartbeat(session, clientInstanceID string, storedAt time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.records[presenceKey{session, clientInstanceID}] = storedAt
}

// Remove deletes the record of one process of session.
func (p *Presence) Remove(session, clientInstanceID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.records, presenceKey{session, clientInstanceID})
}

// Read answers the record of one process of session, or ErrNotFound when it has none or it is gone.
func (p *Presence) Read(ctx context.Context, session, clientInstanceID string) (rolelease.PresenceRecord, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	storedAt, ok := p.records[presenceKey{session, clientInstanceID}]
	if !ok || time.Since(storedAt) >= PresenceExpiry {
		return rolelease.PresenceRecord{}, rolelease.ErrNotFound
	}
	return rolelease.PresenceRecord{Session: session, ClientInstanceID: clientInstanceID, StoredAt: storedAt}, nil
}
