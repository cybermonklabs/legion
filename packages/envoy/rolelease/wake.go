package rolelease

import (
	"crypto/hmac"
	"crypto/sha256"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const gapPush = 5 * time.Minute

// Unread is a copy that waits in the role's mailbox.
type Unread struct {
	ID string
	Mentions
}

// NudgeKind is whom the service tells that mail waits.
type NudgeKind uint8

const (
	// NudgePush tells the holder that runs.
	NudgePush NudgeKind = iota + 1
	// NudgeRole stores a wake for the agent of the role, whose holder does not run or that has none.
	NudgeRole
)

// Nudge is a push or a wake. The fields that its kind does not use are empty, so none of them can slip
// into a message that may not hold it.
type Nudge struct {
	Kind    NudgeKind
	Role    Role
	ID      string
	Epoch   uint64
	Session string
	Context string
}

const roleWakePrefix = "legion.wake.role."

// HasNewGap says that a holder that runs has to be told that messages of the role ended unread, or that the store of
// its group was restored: for some minutes after that, since a push can be lost, and once in 72 hours by a process
// that has told nobody of it, since the one that noted it can have stopped.
func (f Facts) HasNewGap() bool {
	gap := f.Lease.Gap(f.RestoredAt, f.Now)
	return f.HasFreshGap() || f.Now.Sub(gap) < CopyAge && gap.After(f.GapTold)
}

// HasFreshGap says that a gap is new by its time alone, whoever has told the holder of it.
func (f Facts) HasFreshGap() bool { return f.Now.Sub(f.Lease.Gap(f.RestoredAt, f.Now)) < gapPush }

// NudgeFor says whom to tell of the mail of one role, in stored order: of the one message that a send has
// stored, or of all that waits in a minute pass. It is nil if nothing waits that somebody could see, and for a
// holder that runs where its context is unknown. A holder that runs is also told of a gap for which
// HasNewGap says so.
//
// A wake's id changes with the hour, with the first message and with the time at which the agent was last
// seen. So a wake that led to nothing is repeated each hour, and an agent that woke and crashed is woken
// again. key is the service's own secret: without it a session could take an id first, and the wake would
// be dropped as a repeat.
func NudgeFor(f Facts, mail []Unread, public Public, key []byte) *Nudge {
	held := f.Held()
	i := slices.IndexFunc(mail, func(u Unread) bool {
		return u.Placed && u.Login.Fulfillable() && (held.Holder == nil || holderSees(u.Mentions, *held.Holder, public) != No)
	})
	running := held.Holds && (held.State == native.HolderLive || held.State == "")
	switch {
	case running && held.Holder.Context != "" && (i >= 0 || f.HasNewGap()):
		return &Nudge{Kind: NudgePush, Role: f.Lease.Role, Epoch: held.Epoch, Session: held.Holder.Session, Context: held.Holder.Context}
	case running, i < 0:
		return nil
	}
	return &Nudge{Kind: NudgeRole, Role: f.Lease.Role, ID: roleWakePrefix + digestOf(hmac.New(sha256.New, key), f.Lease.Role.Key(), mail[i].ID,
		strconv.FormatInt(orZero(millis(f.Presence.Seen)), 10), strconv.FormatInt(f.Now.Unix()/3600, 10))}
}
