package rolelease

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/sessiontiming"
)

const (
	goneAfter = time.Hour
	firstBeat = 2 * time.Minute
)

// Presence is what the store of presences says about one process of a session. If Read is false, the store
// gave no answer, and the other fields count for nothing. Seen is zero if there is no record. Since is when
// the store was made: every session writes its record again within one live window after it, so until then a
// missing record is unknown. WriterAway says that the read service, which writes the presences of the native
// sessions, is away, or not back for one live window: an old or missing record of such a session is unknown
// then, too. A holder is native if its lease has a context. Takes is what the record says of the delivery
// modes, and is unknown without one.
type Presence struct {
	Read       bool
	Seen       time.Time
	Since      time.Time
	WriterAway bool
	Takes      Modes
}

// Modes is the delivery modes that a process takes, where Known, and unknown otherwise. A process with none takes
// only a message that asks for none.
type Modes struct {
	Known bool
	Names []string
}

// Facts is what the stores say about one role. Lease is Lease{Role: role} if the role has none. Presence is that
// of the holder's process, and a zero one is unknown. LeasesLostAt is when the leases of the role's group were
// last lost. GapTold is the gap that this process last told a holder of the role of, zero for none.
type Facts struct {
	Lease        Lease
	Presence     Presence
	LeasesLostAt time.Time
	RestoredAt   time.Time
	GapTold      time.Time
	Now          time.Time
}

// Held is who holds a role now. State is empty if nobody knows it.
type Held struct {
	Holds  bool
	Holder *Holder
	Epoch  uint64
	State  native.HolderState
}

// State is how the process of a native session counts at this time, empty if nobody can say.
func (p Presence) State(now time.Time) native.HolderState {
	switch age := now.Sub(p.Seen); {
	case !p.Read, p.Seen.IsZero() && now.Sub(p.Since) <= sessiontiming.LiveWindow, p.WriterAway && age > sessiontiming.LiveWindow:
		return ""
	case p.Seen.IsZero(), age > goneAfter:
		return native.HolderGone
	case age > sessiontiming.LiveWindow:
		return native.HolderUnresponsive
	}
	return native.HolderLive
}

func (f Facts) seenAs() native.HolderState {
	p, holder := f.Presence, f.Lease.Holder
	p.WriterAway = p.WriterAway && holder != nil && holder.Context != ""
	return p.State(f.Now)
}

func (f Facts) state() native.HolderState {
	state, holder := f.seenAs(), f.Lease.Holder
	if state != native.HolderLive && holder != nil && f.Presence.Seen.Before(holder.ClaimedAt) && f.Now.Sub(holder.ClaimedAt) < firstBeat {
		return ""
	}
	return state
}

// Held weighs the lease and the presence. A role that was handed back is free one live window later. A session
// claims before its first heartbeat has landed. So for firstBeat after a claim nobody knows the state of a holder
// that looks silent and was not seen since.
func (f Facts) Held() Held {
	holder := f.Lease.Holder
	if holder == nil || !holder.HandedBackAt.IsZero() && f.Now.Sub(holder.HandedBackAt) >= sessiontiming.LiveWindow {
		return Held{}
	}
	return Held{Holds: true, Holder: holder, Epoch: f.Lease.Epoch, State: f.state()}
}

func (f Facts) justLost() bool {
	return f.Lease.None() && f.Now.Sub(f.LeasesLostAt) < sessiontiming.LiveWindow
}

func (f Facts) tell(h Held, by Caller, public Public) *native.RoleLeaseHolder {
	if h.State == "" || by.seesSession(*h.Holder, public) != Yes {
		return nil
	}
	return f.leaseHolder(h)
}

func (f Facts) leaseHolder(h Held) *native.RoleLeaseHolder {
	return &native.RoleLeaseHolder{
		Session: h.Holder.Session, ClientInstanceID: h.Holder.Process, HolderState: h.State,
		LastSeen: millis(f.Presence.Seen), HandedBack: !h.Holder.HandedBackAt.IsZero(),
	}
}
