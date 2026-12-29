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
// then, too. A holder is native if its lease has a context, or if the key of a suspended role alone names it:
// a key holds no context, and only a native session is suspended.
type Presence struct {
	Read       bool
	Seen       time.Time
	Since      time.Time
	WriterAway bool
}

// Mark is what the store of suspend marks says about one session. Stands is Unknown if the mark cannot be
// read, and also if it can be missing because its store was lost. No two marks have the same ID. SetAt is for
// a mark that stands. EndedAt and StoredAt are for one that ended, and zero if there is none: when it ended by its
// owner's clock, and when the store took that end. Spoiled is for an Unknown one that is there: its value cannot be read
// or decoded, or its end has no time in the store. By is the reading behind a mark that does not stand, and nil says of
// no mark that it is over. OwnerGone is for one that stands though an operator has said that its owner never comes back.
type Mark struct {
	Stands   Answer
	Spoiled  bool
	ID       string
	SetAt    time.Time
	EndedAt  time.Time
	StoredAt time.Time
	By       Reading

	OwnerGone bool
}

// Reading says whether what was read ends the mark with id, by the rule that every service has in common (marks.Ends).
type Reading interface{ Ends(id string) bool }

// Ends says that the mark that answer names is over. NoMark names no mark, so an answer with it goes as soon as none
// stands.
func (m Mark) Ends(answer string) bool {
	return m.Stands == No && (answer == NoMark || m.By != nil && m.By.Ends(answer))
}

// Facts is what the stores say about one role. A zero Mark and a zero Presence are unknown, and both are
// those of the session and the process that Named names. Lease is Lease{Role: role} if the role has none. Key
// is that of a suspended role. It has to be read if WantsKey says so, and always for a claim, for a release
// and for TidyKey. LeasesLostAt is when the leases of the role's group were last lost.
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

// Shown is how a native session counts for everybody else at this time, without regard to a role, empty if nobody
// can say. A session whose suspend mark stands is not gone, however long it is silent.
func Shown(p Presence, m Mark, now time.Time) native.HolderState {
	f := Facts{Lease: Lease{Holder: &Holder{}}, Mark: m, Presence: p, Now: now}
	return Held{State: f.state(), Suspended: m.Stands}.shown()
}

// WantsKey says that the key of a suspended role decides who holds the role: there is no lease, or the mark is
// gone without a word of its end while its agent is silent.
func (f Facts) WantsKey() bool {
	return f.Lease.None() || f.Mark.gone() && f.seenAs() != native.HolderLive
}

func (f Facts) seenAs() native.HolderState {
	p, holder := f.Presence, f.Named()
	p.WriterAway = p.WriterAway && holder != nil && (holder.Context != "" || f.Lease.None())
	return p.State(f.Now)
}

func (m Mark) gone() bool { return m.Stands == No && m.EndedAt.IsZero() }

// Over is the time from which an agent has one live window to come back after its mark: the later one of the end's own
// time and the store's. An owner can write an older end late, over a newer one.
func (m Mark) Over() time.Time {
	if m.StoredAt.After(m.EndedAt) {
		return m.StoredAt
	}
	return m.EndedAt
}

func (f Facts) returning() bool {
	ended := f.Mark.Over()
	if f.Mark.gone() && f.Key != nil && f.Named() != nil && f.Named().Session == f.Key.Session {
		ended = f.Key.EndedAt
		if ended.IsZero() {
			return true
		}
	}
	return f.Mark.Stands == No && f.Now.Sub(ended) < sessiontiming.LiveWindow
}

func (f Facts) keepsKey() Answer {
	if f.returning() {
		return Yes
	}
	return f.Mark.Stands
}

func (f Facts) state() native.HolderState {
	state, holder := f.seenAs(), f.Named()
	starts := holder != nil && f.Presence.Seen.Before(holder.ClaimedAt) && f.Now.Sub(holder.ClaimedAt) < firstBeat
	if back := f.returning(); back && !f.Presence.Seen.After(f.Mark.Over()) || state != native.HolderLive && (starts || back) {
		return ""
	}
	return state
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
// mark comes first: neither a hand-back nor a missing presence frees the role then. For one live window after
// it nobody knows the state of an agent that has not been seen again.
func (f Facts) Held() Held {
	h := Held{Holds: Yes, Holder: f.Named(), State: f.state(), Suspended: f.Mark.Stands, Kept: f.Mark.Stands}
	switch {
	case h.Holder == nil:
		h.Holds = No
	case f.Lease.None():
		h.ByKey, h.Epoch, h.Kept = true, f.Key.Epoch, f.keepsKey()
		h.Holds = h.Kept
	default:
		h.Epoch = f.Lease.Epoch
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
	case h.State == "", h.State == native.HolderLive, h.Suspended == No:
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
