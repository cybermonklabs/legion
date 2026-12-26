package session

import (
	"context"

	"github.com/sjawhar/envoy/listenerwire"
)

// ReceivingCredential is the credential a registration receives under. RecordedAt is the
// registration time of the write that recorded it: a listener that does not know the field keeps
// it while moving the registration time, which leaves it unrecorded.
type ReceivingCredential struct {
	Credential listenerwire.SessionCredential `json:"credential"`
	RecordedAt int64                          `json:"recorded_at"`
	Settled    bool                           `json:"settled"`
}

// ReceivingCredential answers the registration's receiving credential, false where none is recorded.
func (e SessionEntry) ReceivingCredential() (*listenerwire.SessionCredential, bool) {
	if e.Receiving == nil || e.Receiving.RecordedAt == 0 || e.Receiving.RecordedAt != e.UpdatedAt {
		return nil, false
	}
	return &e.Receiving.Credential, true
}

func (e *SessionEntry) stampReceiving() {
	if e.Receiving == nil {
		return
	}
	receiving := *e.Receiving
	receiving.RecordedAt = e.UpdatedAt
	e.Receiving = &receiving
}

func sameReceiving(a, b *ReceivingCredential) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Settled == b.Settled && a.Credential.Equal(b.Credential)
}

// SameReceivingRegistration reports whether other is the same registration under the same
// receiving credential. A heartbeat's new registration time alone does not change a recorded one.
func (e SessionEntry) SameReceivingRegistration(other SessionEntry) bool {
	if e.AdmissionToken != other.AdmissionToken {
		return false
	}
	left, leftKnown := e.ReceivingCredential()
	right, rightKnown := other.ReceivingCredential()
	if leftKnown != rightKnown {
		return false
	}
	if !leftKnown {
		return e.UpdatedAt == other.UpdatedAt
	}
	return left.Equal(*right)
}

func sameScopeCredential(a, b *listenerwire.SessionCredential) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

type receivingRegistrationKey struct{}

type receivingRegistrationFence struct {
	entry SessionEntry
	found bool
}

// WithReceivingRegistration binds writes made with ctx to the registration that was read before
// its credential use was reported, so a newer registration is not overwritten.
func WithReceivingRegistration(ctx context.Context, entry SessionEntry, found bool) context.Context {
	return context.WithValue(ctx, receivingRegistrationKey{}, receivingRegistrationFence{entry: entry, found: found})
}

func receivingRegistrationHolds(ctx context.Context, entry SessionEntry, found bool) bool {
	fence, bound := ctx.Value(receivingRegistrationKey{}).(receivingRegistrationFence)
	return !bound || fence.found == found && (!found || fence.entry.SameReceivingRegistration(entry))
}
