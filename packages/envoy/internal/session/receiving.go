package session

import (
	"slices"

	"github.com/sjawhar/envoy/listenerwire"
)

// ReceivingCredential is the credential a registration receives under. RecordedAt and Registration are the registration
// time and the admission token of the write that recorded it. A listener that does not know the field keeps it while it
// writes its own two, or while it narrows the entry's projects alone: each leaves it unrecorded.
type ReceivingCredential struct {
	Credential   listenerwire.SessionCredential `json:"credential"`
	RecordedAt   int64                          `json:"recorded_at"`
	Registration string                         `json:"registration,omitempty"`
	Settled      bool                           `json:"settled"`
}

// ReceivingCredential answers the registration's receiving credential, false where none is recorded.
func (e SessionEntry) ReceivingCredential() (*listenerwire.SessionCredential, bool) {
	if e.Receiving == nil || e.Receiving.RecordedAt == 0 || e.Receiving.RecordedAt != e.UpdatedAt ||
		e.Receiving.Registration != e.AdmissionToken || !slices.Equal(e.Receiving.Credential.Projects, e.Projects) {
		return nil, false
	}
	return &e.Receiving.Credential, true
}

func (e *SessionEntry) stampReceiving() {
	if e.Receiving == nil {
		return
	}
	receiving := *e.Receiving
	receiving.RecordedAt, receiving.Registration = e.UpdatedAt, e.AdmissionToken
	e.Receiving = &receiving
}

func sameReceiving(a, b *ReceivingCredential) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Settled == b.Settled && a.Credential.Equal(b.Credential)
}

func sameReceivingCredential(a, b *ReceivingCredential) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Credential.Equal(b.Credential)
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
