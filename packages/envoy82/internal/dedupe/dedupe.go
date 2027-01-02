package dedupe

import (
	"slices"
	"strings"
	"time"
)

// The ages a record counts for. A delivered record stops repeats for DeliveredAge; an attempt the
// delivery kept (Keep), which a pair a delivery disposed of for good leaves, for AttemptedAge.
const (
	DeliveredAge = 10 * time.Minute
	AttemptedAge = 5 * time.Minute
)

func attemptHolds(age time.Duration, kept bool, takeoverAfter time.Duration) bool {
	limit := takeoverAfter
	if kept {
		limit = AttemptedAge
	}
	return age < limit
}

func deliveredStops(age time.Duration) bool {
	return age < DeliveredAge
}

// Key identifies one delivery: an envelope's dedupe key to one session.
type Key struct {
	DedupeKey string
	SessionID string
}

// Verdict is the ledger's answer to an Attempt.
type Verdict uint8

const (
	// Proceed: this process now holds the pair's attempt and delivers or forwards it, then
	// settles the attempt with Record, Clear or Keep.
	Proceed Verdict = iota + 1
	// Delivered: the pair was delivered within DeliveredAge; the message is skipped and acked.
	Delivered
	// InFlight: this process holds the pair's attempt and has not resolved it: the attempt is not
	// settled yet and younger than the takeover age (its delivery may still be running), or the
	// delivery kept it (Keep) less than AttemptedAge ago. The message is skipped and acked. An
	// attempted record of this process that it holds no such attempt for (a clear that could not
	// be written, a write whose reply was lost) is taken over, which is Proceed.
	InFlight
	// Deferred: another process attempted the pair less than its takeover age ago and may still
	// be delivering it. The durable lane retries the message once RetryIn has passed, when the
	// attempt is old enough to take over; a core lane skips it.
	Deferred
)

func (v Verdict) String() string {
	switch v {
	case Proceed:
		return "proceed"
	case Delivered:
		return "delivered"
	case InFlight:
		return "in_flight"
	case Deferred:
		return "deferred"
	default:
		return "none"
	}
}

type Forward struct {
	Digest   string
	Holder   string
	Sequence uint64
}

// Attempt is the ledger's answer for one pair. The zero Attempt holds nothing: Record, Clear and
// Keep of it touch nothing, which is how a lane that delivers without the ledger settles its pairs.
type Attempt struct {
	Verdict  Verdict
	RetryIn  time.Duration
	Forwards []Forward

	pair     Key
	key      string
	revision uint64
}

func (a Attempt) Clone() Attempt {
	a.pair = Key{DedupeKey: strings.Clone(a.pair.DedupeKey), SessionID: strings.Clone(a.pair.SessionID)}
	a.key = strings.Clone(a.key)
	a.Forwards = slices.Clone(a.Forwards)
	for i, forward := range a.Forwards {
		a.Forwards[i] = Forward{Digest: strings.Clone(forward.Digest), Holder: strings.Clone(forward.Holder), Sequence: forward.Sequence}
	}
	return a
}

// Ledger is the delivery ledger a listener's delivery paths ask before they forward a role-lane
// message to a session or record a copy it read itself. No listener of this build asks one yet; the
// listener of dispatch://INFRA-6344 will. KV and Memory are its two implementations, and Joining
// moves from the one to the other.
type Ledger interface {
	Attempt(dedupeKey, sessionID string) (Attempt, error)
	Record(attempt Attempt, forwards ...Forward) error
	Clear(attempt Attempt) error
	Keep(attempt Attempt)
	RecordForward(dedupeKey, sessionID string, forward Forward) error
}

var (
	_ Ledger = (*KV)(nil)
	_ Ledger = (*Memory)(nil)
	_ Ledger = (*Joining)(nil)
)
