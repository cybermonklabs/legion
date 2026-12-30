package rolelease

import (
	"crypto/hmac"
	"crypto/sha256"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Unread is a copy that waits in the role's mailbox.
type Unread struct {
	ID string
	// First is when the message was first stored.
	First time.Time
	Copy  CopyRecord
}

// NudgeKind is whom the service tells that mail waits.
type NudgeKind uint8

const (
	// NudgeNone tells nobody: nothing waits that somebody could see, or it is unknown whom to tell.
	NudgeNone NudgeKind = iota
	// NudgePush tells the holder that runs.
	NudgePush
	// NudgeOwner stores a wake for the owner of a suspended session. It names no role and no project.
	NudgeOwner
	// NudgeRole stores a wake for the agent of the role, whose holder does not run or that has none.
	NudgeRole
)

// Nudge is a push or a wake. The fields that its kind does not use are empty, so none of them can slip
// into a message that may not hold it.
type Nudge struct {
	Kind NudgeKind
	// ID is the message id of a wake.
	ID string
	// Role is the Key of the role, for NudgePush and NudgeRole.
	Role string
	// Epoch and Context are for NudgePush, Session also for NudgeOwner.
	Epoch   uint64
	Session string
	Context string
	// Since is how long mail waits, for NudgeOwner.
	Since time.Time
}

// NextNudge says whom to tell of the mail of one role, in stored order: of the one message that a send
// has stored, or of all that waits in a minute pass. A wake's id changes with the hour, with the first
// message and with the time at which the agent was last seen. So a wake that led to nothing is repeated
// each hour, and an agent that woke and crashed is woken again. key is the service's own secret:
// without it a session could take an id first, and the wake would be dropped as a repeat.
func NextNudge(f Facts, mail []Unread, public Public, key []byte) Nudge {
	held := f.Held()
	first := func(sees func(c CopyRecord) bool) *Unread {
		for i := range mail {
			if mail[i].Copy.Placed && sees(mail[i].Copy) {
				return &mail[i]
			}
		}
		return nil
	}
	notHidden := func(c CopyRecord) bool { return held.Holder == nil || holderSees(c, *held.Holder, public) != No }
	id := func(prefix string, u *Unread) string {
		return prefix + digestOf(hmac.New(sha256.New, key), f.Lease.Role.Key(), u.ID,
			strconv.FormatInt(orZero(millis(f.Presence.Seen)), 10), strconv.FormatInt(f.Now.Unix()/3600, 10))
	}
	switch running := held.State == native.HolderLive || held.State == ""; {
	case held.Holds == Yes && held.Suspended == Yes:
		if u := first(func(c CopyRecord) bool { return markSees(c, f.Mark.Sees, public) == Yes }); u != nil {
			return Nudge{Kind: NudgeOwner, ID: id(native.FanoutMsgIDPrefix+native.LaneKindMarkedMail+":", u), Session: held.Holder.Session, Since: u.First}
		}
	case held.Holds == Unknown, held.ByKey && running:
	case held.Holds == Yes && running:
		if u := first(notHidden); u != nil && held.Holder.Context != "" {
			return Nudge{Kind: NudgePush, Role: f.Lease.Role.Key(), Epoch: held.Epoch, Session: held.Holder.Session, Context: held.Holder.Context}
		}
	case held.Holds == Yes && held.Suspended == Unknown:
	default:
		if u := first(notHidden); u != nil {
			return Nudge{Kind: NudgeRole, ID: id("legion.wake.role.", u), Role: f.Lease.Role.Key()}
		}
	}
	return Nudge{}
}
