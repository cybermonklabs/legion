package rolelease

import (
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// CopyAge is how long a message waits for its receipt before it ends.
const CopyAge = 72 * time.Hour

const maxEpoch = native.JSONSequenceMax

// Holder is the session that holds a role.
type Holder struct {
	Session string
	// Process is the client_instance_id, empty for a process that sent none.
	Process   string
	Principal string
	// Context is the context that claimed last, where a push goes. It is empty if nobody knows it.
	Context string
	// Owner is the program that suspends and resumes the session, by the sign-in of that context. It is
	// empty if there is none.
	Owner string
	// Sees is what that context sees. If it is not known, no push and no wake is held back.
	Sees native.Visibility
	// ClaimedAt is when the session became the holder. A new context keeps it.
	ClaimedAt time.Time
	// HandedBackAt is when the session gave the role back, zero if it did not.
	HandedBackAt time.Time
}

// Lease says who holds a role. Lease{Role: role} is no lease.
type Lease struct {
	Role   Role
	Holder *Holder
	// Epoch is that of the holder, or of the last one after a release. A lease without an epoch only
	// notes a gap, and counts as no lease in every decision.
	Epoch      uint64
	ReleasedAt time.Time
	GapAt      time.Time
	// GoneAt is when the clean-up first found the holder gone.
	GoneAt time.Time
}

// None says that nobody claimed the role since the leases were last lost.
func (l Lease) None() bool { return l.Epoch == 0 }

type holderWire struct {
	Session      string    `json:"session"`
	Process      string    `json:"process"`
	Principal    *string   `json:"principal"`
	Context      string    `json:"context"`
	Owner        string    `json:"owner"`
	Sees         *[]string `json:"sees"`
	ClaimedAt    *int64    `json:"claimed_at"`
	HandedBackAt *int64    `json:"handed_back_at"`
}

type leaseWire struct {
	V          int         `json:"v"`
	Project    string      `json:"project"`
	Role       string      `json:"role"`
	Holder     *holderWire `json:"holder"`
	Epoch      *uint64     `json:"epoch"`
	ReleasedAt *int64      `json:"released_at"`
	GapAt      *int64      `json:"gap_at"`
	GoneAt     *int64      `json:"gone_at"`
}

// WithGap notes that a message of the role ended unread at this time. The epoch stays as it is.
func (l Lease) WithGap(at time.Time) Lease {
	if at.After(l.GapAt) {
		l.GapAt = at
	}
	return l
}

// Gap is the last time at which messages of the role ended unread or can have been lost, zero for
// none. restoredAt is when the store of the role's group was last restored. It counts for 72 hours:
// a message that was lost then would have ended by now.
func (l Lease) Gap(restoredAt, now time.Time) time.Time {
	if now.Sub(restoredAt) < CopyAge && restoredAt.After(l.GapAt) {
		return restoredAt
	}
	return l.GapAt
}

// Repeat says whether an earlier holder may have handled a copy that was first stored at this time.
func (l Lease) Repeat(first time.Time) bool {
	return l.Holder != nil && first.Before(l.Holder.ClaimedAt)
}

func (l Lease) check() error {
	if _, err := NewRole(l.Role.Project, l.Role.Name); err != nil {
		return err
	}
	switch h := l.Holder; {
	case l.Epoch > maxEpoch:
		return fmt.Errorf("epoch %d is too large", l.Epoch)
	case l.None() && (h != nil || l.GapAt.IsZero()):
		return errors.New("a lease without an epoch does more than note a gap")
	case (l.Epoch > 0 && h == nil) != !l.ReleasedAt.IsZero():
		return errors.New("a lease has a time of its release exactly when it has an epoch and no holder")
	case h == nil && !l.GoneAt.IsZero():
		return errors.New("a holder that is not there has gone")
	case h == nil:
		return checkTimes(l.ReleasedAt, l.GapAt)
	case h.ClaimedAt.IsZero():
		return errors.New("the holder never claimed")
	case h.Context != "" && !native.ValidContextID(h.Context):
		return fmt.Errorf("%q is no context", h.Context)
	default:
		return errors.Join(checkSession(h.Session, h.Process), checkOwner(h.Owner), checkProjects(h.Sees.Projects),
			checkTimes(l.GapAt, l.GoneAt, h.ClaimedAt, h.HandedBackAt))
	}
}

// EncodeLease is the stored text of l. It refuses what DecodeLease refuses.
func EncodeLease(l Lease) ([]byte, error) {
	wire := leaseWire{
		V: recordVersion, Project: l.Role.Project, Role: l.Role.Name, Epoch: orNull(l.Epoch),
		ReleasedAt: millis(l.ReleasedAt), GapAt: millis(l.GapAt), GoneAt: millis(l.GoneAt),
	}
	if h := l.Holder; h != nil {
		wire.Holder = &holderWire{
			Session: h.Session, Process: h.Process, Principal: orNull(h.Principal), Context: h.Context, Owner: h.Owner,
			ClaimedAt: millis(h.ClaimedAt), HandedBackAt: millis(h.HandedBackAt),
		}
		if h.Sees.Known {
			wire.Holder.Sees = &h.Sees.Projects
		}
	}
	return encodeRecord("the lease of "+l.Role.Key(), l.check(), wire)
}

// DecodeLease reads the lease that is stored under role.Key(). An error is never "no lease".
func DecodeLease(role Role, raw []byte) (Lease, error) {
	return decodeRecord("the lease of "+role.Key(), raw, func(wire leaseWire) Lease {
		l := Lease{
			Role: Role{Project: wire.Project, Name: wire.Role}, Epoch: orZero(wire.Epoch),
			ReleasedAt: instant(wire.ReleasedAt), GapAt: instant(wire.GapAt), GoneAt: instant(wire.GoneAt),
		}
		if h := wire.Holder; h != nil {
			l.Holder = &Holder{
				Session: h.Session, Process: h.Process, Principal: orZero(h.Principal), Context: h.Context, Owner: h.Owner,
				Sees:      native.Visibility{Known: h.Sees != nil, Projects: orZero(h.Sees)},
				ClaimedAt: instant(h.ClaimedAt), HandedBackAt: instant(h.HandedBackAt),
			}
		}
		return l
	}, func(l Lease) ([]byte, error) {
		if l.Role != role {
			return nil, fmt.Errorf("it is the lease of %s", l.Role.Key())
		}
		return EncodeLease(l)
	})
}
