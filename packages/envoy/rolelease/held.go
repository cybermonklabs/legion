package rolelease

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/sessiontiming"
)

const goneAfter = time.Hour

// Presence is what the store of presences says about one process of a session.
type Presence struct {
	// Read is false if the store gave no answer. The other fields count for nothing then.
	Read bool
	// Seen is the store's time of the record, zero if there is none.
	Seen time.Time
	// Since is when the store was made. Every session writes its record again within one live window
	// after it, so until then a missing record is unknown.
	Since time.Time
}

// Mark is what the store of suspend marks says about one session.
type Mark struct {
	// Stands is Unknown if the mark cannot be read, or can be missing because its store was lost.
	Stands Answer
	// EndedAt is when the last mark ended, zero if no trace of one is left.
	EndedAt time.Time
	// The rest is that of a standing mark: its number, which starts again with each actor and with each
	// binding of the session to one, the projects that it lists, and the subject where the session's owner
	// reads.
	Number  uint64
	Actor   string
	Binding uint64
	Lane    string
	Sees    native.Visibility
}

// Facts is what the stores say about one role. A zero Mark and a zero Presence are unknown.
type Facts struct {
	// Lease is Lease{Role: role} if the role has none.
	Lease Lease
	// Key is the key of a suspended role, nil if there is none. It counts only without a lease, so
	// it has to be read then, and always for a claim, for a release and for TidyKey.
	Key *SuspendedRole
	// Mark and Presence are those of the session and the process that Named names.
	Mark     Mark
	Presence Presence
	// LeasesLostAt is when the leases of the role's group were last lost, zero for never. A claim and
	// an act of the holder do not look at it.
	LeasesLostAt time.Time
	Now          time.Time
}

// Held is who holds a role now, for everybody but the session that a key of a suspended role names.
type Held struct {
	// Holds says whether anybody holds the role. It is unknown if that rests on a mark that cannot be
	// read. If it is No, the other fields are empty.
	Holds  Answer
	Holder *Holder
	Epoch  uint64
	// State is empty if it is unknown.
	State native.HolderState
	// Suspended says whether the holder's suspend mark stands.
	Suspended Answer
	// Kept says whether only a hard claim of another session takes the role.
	Kept Answer
	// ByKey is a role whose lease was lost, and that the key of a suspended role keeps.
	ByKey bool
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
		return &Holder{Session: k.Session, Process: k.Process, Principal: k.Principal, Sees: f.Mark.Sees}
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

// justLost says that a role without a lease can still have a holder: the agents at work claim again
// within one live window after the leases were lost.
func (f Facts) justLost() bool {
	return f.Lease.None() && f.Now.Sub(f.LeasesLostAt) < sessiontiming.LiveWindow
}

// shown is the state that an answer gives, empty if nobody can say. A suspended session comes back, so it
// is never called gone.
func (h Held) shown() native.HolderState {
	switch {
	case h.State != native.HolderGone || h.Suspended == No:
		return h.State
	case h.Suspended == Yes:
		return native.HolderUnresponsive
	}
	return ""
}

func (f Facts) tell(h Held, by Caller) *native.RoleLeaseHolder {
	state := h.shown()
	if state == "" || !by.seesSession(*h.Holder) {
		return nil
	}
	return &native.RoleLeaseHolder{
		Session: h.Holder.Session, ClientInstanceID: h.Holder.Process, HolderState: state,
		LastSeen: millis(f.Presence.Seen), HandedBack: !h.Holder.HandedBackAt.IsZero(),
	}
}
