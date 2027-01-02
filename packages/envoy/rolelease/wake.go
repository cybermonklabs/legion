package rolelease

import (
	"crypto/hmac"
	"crypto/sha256"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Unread is a copy that waits in the role's mailbox. DeliveryID is the id under which the agent's adapter shows
// the message (listenerwire.DeliveryID), where the reader knows it.
type Unread struct {
	ID         string
	DeliveryID string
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
// into a message that may not hold it. A wake's Messages are the delivery ids of the mail it is for, in stored order.
type Nudge struct {
	Kind           NudgeKind
	Role           Role
	ID             string
	Epoch          uint64
	Session        string
	Context        string
	Messages       []string
	PublicMessages []string
}

const roleWakePrefix = "legion.wake.role."

// NudgeFor says whom to tell of the mail of one role, in stored order: of the one message that a send has
// stored, or of all that waits in a minute pass. It is nil if nothing waits that somebody could see, if it
// is unknown whom to tell, and for a suspended holder that does not run.
//
// A wake's id changes with the hour, with the first message and with the time at which the agent was last
// seen. So a wake that led to nothing is repeated each hour, and an agent that woke and crashed is woken
// again. key is the service's own secret: without it a session could take an id first, and the wake would
// be dropped as a repeat.
func NudgeFor(f Facts, mail []Unread, public Public, key []byte) *Nudge {
	held := f.Held()
	visible := func(u Unread) bool {
		return u.Placed && u.Login.Fulfillable() && (held.Holder == nil || holderSees(u.Mentions, *held.Holder, public) != No)
	}
	i := slices.IndexFunc(mail, visible)
	if i < 0 {
		return nil
	}
	switch running := held.State == native.HolderLive || held.State == ""; {
	case held.Holds == Unknown, held.ByKey && running:
	case held.Holds == Yes && running:
		if held.Holder.Context != "" {
			return &Nudge{Kind: NudgePush, Role: f.Lease.Role, Epoch: held.Epoch, Session: held.Holder.Session, Context: held.Holder.Context}
		}
	case held.Holds == Yes && held.Suspended != No:
	default:
		var messages, shared []string
		project := Caller{Projects: []string{f.Lease.Role.Project}}
		for _, u := range mail[i:] {
			if !visible(u) || u.DeliveryID == "" {
				continue
			}
			if MaySee(u.Mentions, project, public) == Yes && !slices.Contains(messages, u.DeliveryID) {
				messages = append(messages, u.DeliveryID)
			}
			if MaySee(u.Mentions, Caller{}, public) == Yes && !slices.Contains(shared, u.DeliveryID) {
				shared = append(shared, u.DeliveryID)
			}
		}
		return &Nudge{Kind: NudgeRole, Role: f.Lease.Role, Messages: messages, PublicMessages: shared, ID: roleWakePrefix + digestOf(hmac.New(sha256.New, key), f.Lease.Role.Key(), mail[i].ID,
			strconv.FormatInt(orZero(millis(f.Presence.Seen)), 10), strconv.FormatInt(f.Now.Unix()/3600, 10))}
	}
	return nil
}
