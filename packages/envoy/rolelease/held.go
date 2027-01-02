package rolelease

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/sessiontiming"
)

const goneAfter = time.Hour

// Presence is what the store of presences says about one process of a session. If Read is false, the store
// gave no answer, and the other fields count for nothing. Seen is zero if there is no record. Since is when
// the store was made: every session writes its record again within one live window after it, so until then a
// missing record is unknown. Takes is what the record says of the delivery modes, and is unknown without one.
type Presence struct {
	Read  bool
	Seen  time.Time
	Since time.Time
	Takes Modes
}

// Modes is the delivery modes that a process takes, where Known, and unknown otherwise. A process with none takes
// only a message that asks for none.
type Modes struct {
	Known bool
	Names []string
}

// Mark is what the store of suspend marks says about one session. Stands is Unknown if the mark cannot be
// read, and also if it can be missing because its store was lost. No two marks have the same ID.
type Mark struct {
	Stands  Answer
	ID      string
	EndedAt time.Time
}

// Facts is what the stores say about one role. A zero Mark and a zero Presence are unknown, and both are
// those of the session and the process that Named names. Lease is Lease{Role: role} if the role has none. Key
// is that of a suspended role and counts only without a lease, so it has to be read then, and always for a
// claim, for a release and for TidyKey. LeasesLostAt is when the leases of the role's group were last lost.
type Facts struct {
	Lease        Lease
	Key          *SuspendedRole
	Mark         Mark
	Presence     Presence
	LeasesLostAt time.Time
	Now          time.Time
}

// Held is who holds a role now, for everybody but the session that a key of a suspended role names. Holds is
// Unknown if it rests on a mark that cannot be read, and State is empty if nobody knows it. Kept says whether
// only a hard claim of another session takes the role. ByKey says that the lease was lost and that the key of
// the suspended role keeps it.
type Held struct {
	Holds     Answer
	Holder    *Holder
	Epoch     uint64
	State     native.HolderState
	Suspended Answer
	Kept      Answer
	ByKey     bool
}

// State is how the process counts at this time, empty if nobody can say.
func (p Presence) State(now time.Time) native.HolderState {
	switch age := now.Sub(p.Seen); {
	case !p.Read, p.Seen.IsZero() && now.Sub(p.Since) <= sessiontiming.LiveWindow:
		return ""
	case p.Seen.IsZero(), age > goneAfter:
		return native.HolderGone
	case age > sessiontiming.LiveWindow:
		return native.HolderUnresponsive
	}
	return native.HolderLive
}

func (m Mark) keepsKey(now time.Time) Answer {
	if m.Stands == No && now.Sub(m.EndedAt) < sessiontiming.LiveWindow {
		return Yes
	}
	return m.Stands
}

// Named is the session whose mark and presence decide about the role: the holder of the lease, or
// without a lease the session of the key. It is nil if there is neither.
func (f Facts) Named() *Holder {
	if k := f.Key; f.Lease.None() && k != nil {
		return &Holder{Session: k.Session, Process: k.Process, Principal: k.Principal, Owner: k.Owner, Sees: k.Sees}
	}
	return f.Lease.Holder
}

// Held weighs the lease, the key of a suspended role, the suspend mark and the presence. A standing
// mark comes first: neither a hand-back nor a missing presence frees the role then.
func (f Facts) Held() Held {
	h := Held{Holds: Yes, Holder: f.Named(), State: f.Presence.State(f.Now), Suspended: f.Mark.Stands}
	switch {
	case h.Holder == nil:
		h.Holds = No
	case f.Lease.None():
		h.ByKey, h.Epoch, h.Kept = true, f.Key.Epoch, f.Mark.keepsKey(f.Now)
		h.Holds = h.Kept
	default:
		h.Epoch, h.Kept = f.Lease.Epoch, f.Mark.Stands
		if back := h.Holder.HandedBackAt; !back.IsZero() && f.Now.Sub(back) >= sessiontiming.LiveWindow {
			h.Holds = f.Mark.Stands
		}
	}
	if h.Holds == No {
		return Held{Holds: No}
	}
	return h
}

func (f Facts) justLost() bool {
	return f.Lease.None() && f.Now.Sub(f.LeasesLostAt) < sessiontiming.LiveWindow
}

func (h Held) shown() native.HolderState {
	switch {
	case h.State != native.HolderGone || h.Suspended == No:
		return h.State
	case h.Suspended == Yes:
		return native.HolderUnresponsive
	}
	return ""
}

func (f Facts) tell(h Held, by Caller, public Public) *native.RoleLeaseHolder {
	if h.shown() == "" || by.seesSession(*h.Holder, public) != Yes {
		return nil
	}
	return f.leaseHolder(h)
}

func (f Facts) leaseHolder(h Held) *native.RoleLeaseHolder {
	return &native.RoleLeaseHolder{
		Session: h.Holder.Session, ClientInstanceID: h.Holder.Process, HolderState: h.shown(),
		LastSeen: millis(f.Presence.Seen), HandedBack: !h.Holder.HandedBackAt.IsZero(),
	}
}
