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
	// NudgePush tells the holder that runs.
	NudgePush NudgeKind = iota + 1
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
	// Lane is where the owner reads, and Since how long mail waits, for NudgeOwner.
	Lane  string
	Since time.Time
}

const (
	// ownerWakePrefix tells the wakes of this service from those of fan-out on the same lane.
	ownerWakePrefix = "envoy-roles:wake:"
	roleWakePrefix  = "legion.wake.role."
)

// Nudges says whom to tell of the mail of one role, in stored order: of the one message that a send has
// stored, or of all that waits in a minute pass. It tells nobody if nothing waits that somebody could
// see, or if it is unknown whom to tell.
//
// The owner of a session with a standing mark is told also while the session is still present, since
// such a session takes no new turn. A wake's id changes with the hour, with the first message and with
// the time at which the agent was last seen. So a wake that led to nothing is repeated each hour, and
// an agent that woke and crashed is woken again. key is the service's own secret: without it a session
// could take an id first, and the wake would be dropped as a repeat.
func Nudges(f Facts, mail []Unread, public Public, key []byte) []Nudge {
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
	var nudges []Nudge
	marked := held.Holds == Yes && held.Suspended == Yes
	if marked {
		if u := first(func(c CopyRecord) bool { return markSees(c, f.Mark.Sees, public) == Yes }); u != nil {
			nudges = append(nudges, Nudge{Kind: NudgeOwner, ID: id(ownerWakePrefix, u), Session: held.Holder.Session, Lane: f.Mark.Lane, Since: u.First})
		}
	}
	switch running := held.State == native.HolderLive || held.State == ""; {
	case held.Holds == Unknown, held.ByKey && running:
	case held.Holds == Yes && running:
		if u := first(notHidden); u != nil && held.Holder.Context != "" {
			nudges = append(nudges, Nudge{Kind: NudgePush, Role: f.Lease.Role.Key(), Epoch: held.Epoch, Session: held.Holder.Session, Context: held.Holder.Context})
		}
	case marked, held.Holds == Yes && held.Suspended == Unknown:
	default:
		if u := first(notHidden); u != nil {
			nudges = append(nudges, Nudge{Kind: NudgeRole, ID: id(roleWakePrefix, u), Role: f.Lease.Role.Key()})
		}
	}
	return nudges
}
