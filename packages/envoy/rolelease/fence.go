package rolelease

import (
	"math"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const longestTurnMS = uint64(math.MaxInt64 / time.Millisecond)

// TurnKind is the kind of a message on a role's fence subject F(R).
type TurnKind string

// A turn is a writer's short lease on F(R); a release ends the turn whose sequence it names; a
// fence is a move's, taken over a live turn.
const (
	TurnTake    TurnKind = "turn"
	TurnRelease TurnKind = "release"
	TurnFence   TurnKind = "fence"
)

// RoleTurn is a message on F(R) as its writer stated it. A turn names its writer and its stated
// duration, the bound of one write step plus a margin; its end is its server-stored time plus that
// duration. A release names its writer and the sequence of the turn it releases. A fence names the
// move's activation id.
type RoleTurn struct {
	Kind         TurnKind
	Writer       string
	Duration     time.Duration
	Releases     uint64
	ActivationID string
}

// EndsAt is the end of a turn stored at storedAt.
func (t RoleTurn) EndsAt(storedAt time.Time) time.Time { return storedAt.Add(t.Duration) }

type roleTurnWire struct {
	Kind         *string `json:"kind,omitzero"`
	Writer       *string `json:"writer,omitzero"`
	DurationMS   *uint64 `json:"duration_ms,omitzero"`
	Releases     *uint64 `json:"releases,omitzero"`
	ActivationID *string `json:"activation_id,omitzero"`
}

// EncodeRoleTurn encodes a message of F(R). It refuses a message that DecodeRoleTurn would refuse.
func EncodeRoleTurn(turn RoleTurn) ([]byte, error) {
	wire := roleTurnWire{Kind: new(string(turn.Kind))}
	if turn.Writer != "" {
		wire.Writer = new(turn.Writer)
	}
	if turn.Duration != 0 {
		wire.DurationMS = new(uint64(turn.Duration / time.Millisecond))
	}
	if turn.Releases != 0 {
		wire.Releases = new(turn.Releases)
	}
	if turn.ActivationID != "" {
		wire.ActivationID = new(turn.ActivationID)
	}
	data, err := encodeCanonical(wire)
	if err != nil {
		return nil, err
	}
	decoded, err := DecodeRoleTurn(data)
	if err != nil {
		return nil, err
	}
	if decoded.Duration != turn.Duration {
		return nil, malformed(KindRoleTurn, "", "the duration %v is not a whole number of milliseconds", turn.Duration)
	}
	return data, nil
}

// DecodeRoleTurn strictly decodes a message of F(R). It refuses a turn whose duration is longer than
// a time.Duration holds.
func DecodeRoleTurn(data []byte) (RoleTurn, error) {
	var wire roleTurnWire
	if err := decodeStrict(KindRoleTurn, "", data, &wire); err != nil {
		return RoleTurn{}, err
	}
	c := recordCheck{kind: KindRoleTurn}
	turn := RoleTurn{Kind: TurnKind(c.text("kind", wire.Kind))}
	switch turn.Kind {
	case TurnTake:
		turn.Writer = c.text("writer", wire.Writer)
		ms := c.counter("duration_ms", wire.DurationMS, 1)
		if ms > longestTurnMS {
			c.fail("member \"duration_ms\" is %d, above the longest duration of %d", ms, longestTurnMS)
		}
		turn.Duration = time.Duration(ms) * time.Millisecond
		if wire.Releases != nil || wire.ActivationID != nil {
			c.fail("a turn names no released turn and no activation")
		}
	case TurnRelease:
		turn.Writer = c.text("writer", wire.Writer)
		turn.Releases = c.counter("releases", wire.Releases, 1)
		if wire.DurationMS != nil || wire.ActivationID != nil {
			c.fail("a release names no duration and no activation")
		}
	case TurnFence:
		turn.ActivationID = c.hex("activation_id", wire.ActivationID, 32)
		if wire.Writer != nil || wire.DurationMS != nil || wire.Releases != nil {
			c.fail("a move's fence names only its activation")
		}
	default:
		c.fail("member \"kind\" is %q, no message of a role fence", turn.Kind)
	}
	if c.err != nil {
		return RoleTurn{}, c.err
	}
	return turn, nil
}

// RoleTurnWrite describes a message of the role fence on its subject F(R): a turn, its release or
// a move's fence, conditioned on the subject's last sequence being expect, the sequence that the
// writer read and the turn decision admitted. It is outside the registry of write kinds: a refused
// turn is a turn not taken, which its writer acquires again from a new read of F(R); a refused
// release leaves its turn to end at its stated end; and a refused move fence is read again and
// retried within the move's deadline.
func RoleTurnWrite(subject string, turn RoleTurn, expect uint64) (Publish, error) {
	body, err := EncodeRoleTurn(turn)
	if err != nil {
		return Publish{}, err
	}
	kind := WriteRoleTurn
	switch turn.Kind {
	case TurnRelease:
		kind = WriteTurnRelease
	case TurnFence:
		kind = WriteMoveFence
	}
	return NewPublish(kind, subject, "", nil, body).WithExpectedLastSubjectSequence(expect), nil
}

// BindingKind is the kind of a legacy SEND's binding on its binding subject B(A).
type BindingKind string

// A repeat or foreign_duplicate binding names another writer's copy and settles the action stored;
// a refused binding holds the selected refusal and settles the action refused.
const (
	BindingRepeat           BindingKind = "repeat"
	BindingForeignDuplicate BindingKind = "foreign_duplicate"
	BindingRefused          BindingKind = "refused"
)

// FenceBinding is a legacy SEND's binding: the action's publication digest, the kind, and either
// the copy that a repeat or foreign_duplicate binding names, with its keep deadline, or the whole
// selected refusal answer.
type FenceBinding struct {
	Digest string
	Kind   BindingKind
	Copy   *StoredCopy
	Answer *SelectedAnswer
}

// FenceBindingMaxBytes is the longest encoded binding: a refusal that names its holder, with the
// holder's session at native.NativeSessionIDMaxBytes and its process at
// native.PresenceClientInstanceIDMaxBytes, each byte of which can take an escape.
const FenceBindingMaxBytes = len(`{"digest":"`) + 64 + len(`","kind":"refused","answer":{"outcome":"refused","reason":"`) +
	len(ReasonSessionStopped) + len(`","holder":{"session":"`) + native.NativeSessionIDMaxBytes +
	len(`","process":"`) + 2*native.PresenceClientInstanceIDMaxBytes + len(`","holder_state":"`) +
	len(HolderUnresponsive) + len(`"}}}`)

var bindingRefusals = []RefusalReason{ReasonSessionStopped, ReasonUnclaimed, ReasonHolderLapsed, ReasonTooLarge}

type fenceBindingWire struct {
	Digest *string     `json:"digest,omitzero"`
	Kind   *string     `json:"kind,omitzero"`
	Copy   *copyWire   `json:"copy,omitzero"`
	Answer *answerWire `json:"answer,omitzero"`
}

// EncodeFenceBinding encodes a binding. It refuses a binding that DecodeFenceBinding would refuse.
func EncodeFenceBinding(binding FenceBinding) ([]byte, error) {
	wire := fenceBindingWire{Digest: new(binding.Digest), Kind: new(string(binding.Kind)), Copy: copyToWire(binding.Copy), Answer: answerToWire(binding.Answer)}
	data, err := encodeCanonical(wire)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeFenceBinding(data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeFenceBinding strictly decodes a binding. It refuses an unknown kind, a missing field, a
// copy binding without its copy, a refusal without a field its reason requires, and one whose
// holder names an epoch pair, since no lease holds the role of an action that takes a turn.
func DecodeFenceBinding(data []byte) (FenceBinding, error) {
	var wire fenceBindingWire
	if err := decodeStrict(KindFenceBinding, "", data, &wire); err != nil {
		return FenceBinding{}, err
	}
	c := recordCheck{kind: KindFenceBinding}
	binding := FenceBinding{Digest: c.hex("digest", wire.Digest, 64), Kind: BindingKind(c.text("kind", wire.Kind))}
	if wire.Copy != nil {
		binding.Copy = copyFromWire(&c, "copy", *wire.Copy, keepRequired)
	}
	if wire.Answer != nil {
		binding.Answer = answerFromWire(&c, "answer", *wire.Answer)
	}
	switch binding.Kind {
	case BindingRepeat, BindingForeignDuplicate:
		if binding.Copy == nil || binding.Answer != nil {
			c.fail("a %s binding names its copy and no answer", binding.Kind)
		}
	case BindingRefused:
		switch {
		case binding.Answer == nil || binding.Copy != nil:
			c.fail("a refused binding holds its answer and no copy")
		case binding.Answer.Outcome != OutcomeRefused || !slices.Contains(bindingRefusals, binding.Answer.Reason):
			c.fail("a refused binding holds a refusal session_stopped, unclaimed, holder_lapsed or too_large")
		case binding.Answer.Holder != nil && binding.Answer.Holder.Pair != (Pair{}):
			c.fail("a binding is of a role with no lease, whose holder has no epoch pair")
		}
	default:
		c.fail("member \"kind\" is %q, no binding kind", binding.Kind)
	}
	if c.err != nil {
		return FenceBinding{}, c.err
	}
	return binding, nil
}
