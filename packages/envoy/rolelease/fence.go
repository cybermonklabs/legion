package rolelease

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	longestTurnMS    = uint64(math.MaxInt64 / time.Millisecond)
	roleFenceSubject = "notifications.envoy.kept.fence."
)

// TurnKind is the kind of a message on a role's fence subject F(R).
type TurnKind string

// A turn is a writer's short lease on F(R); a release ends the turn whose sequence it names; a
// fence is a move's or a recovery's, taken over a live turn. A commit mark says only that the role has, or
// had, a lease: that of its activation, or the one that a recovery proved. It outlives every original that
// the activation imported, so a recovery that finds no lease finds in it that there was one. An unknown
// mark stops the old path as a commit mark does and proves nothing: a recovery of the lease bucket could
// not tell whether the role had a lease. It stands until a release names it.
const (
	TurnTake    TurnKind = "turn"
	TurnRelease TurnKind = "release"
	TurnFence   TurnKind = "fence"
	TurnCommit  TurnKind = "commit"
	TurnUnknown TurnKind = "unknown"
)

// RoleTurn is a message on F(R) as its writer stated it. A turn names its writer and its stated
// duration, the bound of one write step plus a margin; its end is its server-stored time plus that
// duration. A release names its writer and the sequence of the turn, the fence or the unknown mark that it
// releases. A fence names its activation id and, as its writer, FenceMove or FenceRecovery: a reader of
// F(R) alone must tell the fence of a move, which staged copies, from the one that a recovery took first.
// An activation's commit mark names its activation id. An unknown mark, and the commit mark that a
// recovery stores for a role that it proved, name in Generation the one that the recovery opened, since no
// activation stands behind them.
type RoleTurn struct {
	Kind         TurnKind
	Writer       string
	Duration     time.Duration
	Releases     uint64
	ActivationID string
	Generation   uint64
}

// EndsAt is the end of a turn stored at storedAt.
func (t RoleTurn) EndsAt(storedAt time.Time) time.Time { return storedAt.Add(t.Duration) }

// FenceTurn is the fence that by takes for activationID.
func FenceTurn(by FenceWriter, activationID string) RoleTurn {
	return RoleTurn{Kind: TurnFence, Writer: string(by), ActivationID: activationID}
}

func (t RoleTurn) fenceOf(by FenceWriter) bool { return t.Kind == TurnFence && t.Writer == string(by) }

type roleTurnWire struct {
	Kind         *string `json:"kind,omitzero"`
	Writer       *string `json:"writer,omitzero"`
	DurationMS   *uint64 `json:"duration_ms,omitzero"`
	Releases     *uint64 `json:"releases,omitzero"`
	ActivationID *string `json:"activation_id,omitzero"`
	Generation   *uint64 `json:"generation,omitzero"`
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
	if turn.Generation != 0 {
		wire.Generation = new(turn.Generation)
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
		if wire.Releases != nil || wire.ActivationID != nil || wire.Generation != nil {
			c.fail("a turn names no released turn, no activation and no generation")
		}
	case TurnRelease:
		turn.Writer = c.text("writer", wire.Writer)
		turn.Releases = c.counter("releases", wire.Releases, 1)
		if wire.DurationMS != nil || wire.ActivationID != nil || wire.Generation != nil {
			c.fail("a release names no duration, no activation and no generation")
		}
	case TurnFence:
		turn.ActivationID = c.hex("activation_id", wire.ActivationID, 32)
		turn.Writer = c.text("writer", wire.Writer)
		if c.err == nil && !turn.fenceOf(FenceMove) && !turn.fenceOf(FenceRecovery) {
			c.fail("member \"writer\" is %q, and a fence is a %s's or a %s's", turn.Writer, FenceMove, FenceRecovery)
		}
		if wire.Generation != nil || wire.DurationMS != nil || wire.Releases != nil {
			c.fail("a fence names a generation, a duration or a released turn")
		}
	case TurnCommit, TurnUnknown:
		if turn.Kind == TurnUnknown || wire.Generation != nil {
			turn.Generation = c.generation("generation", wire.Generation)
			if wire.ActivationID != nil {
				c.fail("a recovery's %s mark names an activation", turn.Kind)
			}
		} else {
			turn.ActivationID = c.hex("activation_id", wire.ActivationID, 32)
		}
		if wire.Writer != nil || wire.DurationMS != nil || wire.Releases != nil {
			c.fail("a %s mark names a writer, a duration or a released turn", turn.Kind)
		}
	default:
		c.fail("member \"kind\" is %q, no message of a role fence", turn.Kind)
	}
	if c.err != nil {
		return RoleTurn{}, c.err
	}
	return turn, nil
}

// RoleTurnWrite describes a message of the role fence on its subject F(R): a turn, its release, a
// fence, a commit mark or an unknown mark, conditioned on the subject's last sequence being expect: for a
// turn or a fence the sequence that the writer read and the decision admitted, for a turn's release its own
// turn's, for an activation's mark its own fence's and for a recovery's mark the one that it read. The
// release that ends an unknown mark is DecideMarkRelease's. It is outside the registry of write kinds: a
// refused turn is a turn not taken, which its writer acquires again from a new read of F(R); a refused
// release leaves its turn to end at its stated end; a refused fence is read again and retried within the
// move's deadline, or while the recovery's guard stands; a refused activation's mark is decided again by
// DecideCommitMark; and a refused recovery's mark is decided again from a new read.
func RoleTurnWrite(subject string, turn RoleTurn, expect uint64) (Publish, error) {
	body, err := EncodeRoleTurn(turn)
	if err != nil {
		return Publish{}, err
	}
	kind, id := WriteRoleTurn, ""
	switch turn.Kind {
	case TurnRelease:
		if expect != turn.Releases {
			return Publish{}, fmt.Errorf("%w: a release of the turn at %d is conditioned on %d", ErrInvalidRequest, turn.Releases, expect)
		}
		kind = WriteTurnRelease
	case TurnFence:
		kind = WriteMoveFence
	case TurnCommit:
		kind, id = WriteCommitMark, CommitMarkID(turn.ActivationID)
		if turn.ActivationID == "" {
			id = RecoveryMarkID(turn.Generation, strings.TrimPrefix(subject, roleFenceSubject))
		}
	case TurnUnknown:
		kind, id = WriteUnknownMark, UnknownMarkID(turn.Generation, strings.TrimPrefix(subject, roleFenceSubject))
	}
	return NewPublish(kind, subject, id, nil, body).WithExpectedLastSubjectSequence(expect), nil
}

// CommitMarkID is the message id of an activation's commit mark.
func CommitMarkID(activationID string) string { return "role-commit:" + activationID }

// RecoveryMarkID is the message id of the commit mark that the recovery into generation stores for role. It
// names both, so that one recovery repeats no mark and the next one, or another role's, is not taken for a
// repeat.
func RecoveryMarkID(generation uint64, role string) string {
	return "role-commit:" + generationToken(generation) + ":" + role
}

// UnknownMarkID is the message id of the unknown mark that the recovery into generation stores for role.
func UnknownMarkID(generation uint64, role string) string {
	return "role-unknown:" + generationToken(generation) + ":" + role
}

// StoredTurn is a message of F(R) as the leader stored it.
type StoredTurn struct {
	RoleTurn
	Sequence uint64
	StoredAt time.Time
}

// FenceLog is the leader's complete read of F(R) of Role: every message that the stream StreamID
// retains on Subject, in order. Read is false for a read that was not made, failed or was cut off,
// which proves nothing about any message. The reader names the role whose subject it read, and only
// notifications.envoy.kept.fence.<role> is that role's, so that no other role's mark or fence gives an
// activation authority.
type FenceLog struct {
	Read     bool
	Role     string
	Subject  string
	StreamID string
	Messages []StoredTurn
}

func (l FenceLog) check(role string) error {
	switch {
	case !l.Read:
		return fmt.Errorf("%w: the role's fence subject was not read whole", ErrIncompleteEvidence)
	case l.Role != role || l.Subject != roleFenceSubject+role:
		return fmt.Errorf("%w: the fence read is of role %q on %q, not of %q", ErrInvalidRequest, l.Role, l.Subject, role)
	case !isStreamID(l.StreamID):
		return fmt.Errorf("%w: %q is no stream identity", ErrInvalidRequest, l.StreamID)
	case !slices.IsSortedFunc(l.Messages, func(a, b StoredTurn) int { return cmp.Compare(a.Sequence, b.Sequence) }):
		return fmt.Errorf("%w: the fence read is out of order", ErrInvalidRequest)
	}
	return nil
}

// Last returns the read of the last message, as the turn decisions take it.
func (l FenceLog) Last() FenceRead {
	if len(l.Messages) == 0 {
		return FenceRead{Subject: l.Subject}
	}
	last := l.Messages[len(l.Messages)-1]
	return FenceRead{Subject: l.Subject, Sequence: last.Sequence, Message: &last.RoleTurn, StoredAt: last.StoredAt}
}

// Find returns the last message of kind that names activationID, or nil. It never finds a recovery's mark,
// which names no activation.
func (l FenceLog) Find(kind TurnKind, activationID string) *StoredTurn {
	for _, m := range slices.Backward(l.Messages) {
		if m.Kind == kind && activationID != "" && m.ActivationID == activationID {
			return &m
		}
	}
	return nil
}

// LastMoveFence returns the last fence that a move took, or nil. A recovery stores a fence of its own
// before it reads F(R) for the move that staged a copy, and that one names no such move.
func (l FenceLog) LastMoveFence() *StoredTurn {
	for _, m := range slices.Backward(l.Messages) {
		if m.fenceOf(FenceMove) {
			return &m
		}
	}
	return nil
}

type fenceStanding struct {
	commit  *StoredTurn
	unknown *StoredTurn
	fence   *StoredTurn
}

// standing reads what still closes the subject. A commit mark stands for good. Of the unknown marks the
// last one counts, until a release names it, and that release ends each recovery's fence below it too. A
// recovery's fence with no unknown mark is ended by the release that names it.
func (l FenceLog) standing() fenceStanding {
	var s fenceStanding
	for _, m := range l.Messages {
		switch {
		case m.Kind == TurnCommit:
			s.commit = &m
		case m.Kind == TurnUnknown:
			s.unknown = &m
		case m.fenceOf(FenceRecovery):
			s.fence = &m
		case m.Kind == TurnRelease && s.unknown != nil && m.Releases == s.unknown.Sequence:
			s.unknown, s.fence = nil, nil
		case m.Kind == TurnRelease && s.unknown == nil && s.fence != nil && m.Releases == s.fence.Sequence:
			s.fence = nil
		}
	}
	return s
}

// FenceRelease is the next step of the release that opens F(R) for a role which a decision found without
// a lease: its write, or Open once nothing that a release ends is left on the subject.
type FenceRelease struct {
	Open  bool
	Write *Publish
}

// DecideMarkRelease decides the release that ends an unknown mark, or the fence of the recovery that left
// the role undecided, from log, the leader's whole read of F(R) of role. The release names the last unknown
// mark, or with none standing the recovery's last fence. It is conditioned on the last sequence that log
// holds and not on the one that it names, since a last-hour turn and its release can lie above the mark; a
// refused release is decided again from a new read. Once the stream's age has taken the mark and the fence,
// or a release names them, the subject is Open with no write: the lease bucket's mark alone still closes
// the role, and the caller clears it. A commit mark shows a lease, so no release opens that role, and it
// refuses with ErrRecordState.
func DecideMarkRelease(role string, log FenceLog, writer string) (FenceRelease, error) {
	if err := log.check(role); err != nil {
		return FenceRelease{}, err
	}
	s := log.standing()
	names := s.unknown
	switch {
	case s.commit != nil:
		return FenceRelease{}, fmt.Errorf("%w: a commit mark stands on %s at %d, and no release opens a role that has a lease", ErrRecordState, log.Subject, s.commit.Sequence)
	case names == nil && s.fence == nil:
		return FenceRelease{Open: true}, nil
	case names == nil:
		names = s.fence
	}
	body, err := EncodeRoleTurn(RoleTurn{Kind: TurnRelease, Writer: writer, Releases: names.Sequence})
	if err != nil {
		return FenceRelease{}, err
	}
	write := NewPublish(WriteTurnRelease, log.Subject, "", nil, body).WithExpectedLastSubjectSequence(log.Last().Sequence)
	return FenceRelease{Write: &write}, nil
}

// ErrLeaseLost is a commit mark's attempt whose activation no longer holds the role: its lease does
// not commit the activation, or another message followed its fence, which only a role with no lease
// admits. The attempt writes nothing, and its replica goes back to its start.
var ErrLeaseLost = errors.New("rolelease: the activation's lease was lost")

// MarkDecision is the next step of an activation's commit mark: its stored place, or its write.
type MarkDecision struct {
	Stored *StreamPosition
	Write  *Publish
}

// DecideCommitMark decides the commit mark of activationID on F(R), once the lease that lease reads
// commits it and before any original is retired. It is written only at the sequence of the
// activation's own fence, so a mark that waited at a full store never lands after the lease was
// lost, and log is read again before each attempt, so one that landed is found and not repeated. It
// has no deadline.
func DecideCommitMark(log FenceLog, lease RoleRecord, activationID string) (MarkDecision, error) {
	key, err := keyOf(KindLease, lease.Key)
	if err != nil {
		return MarkDecision{}, err
	}
	if err := log.check(key.Role); err != nil {
		return MarkDecision{}, err
	}
	if mark := log.Find(TurnCommit, activationID); mark != nil {
		return MarkDecision{Stored: &StreamPosition{StreamID: log.StreamID, Sequence: mark.Sequence}}, nil
	}
	fence := log.Find(TurnFence, activationID)
	if fence == nil || fence.Sequence != log.Last().Sequence || !lease.Commits(activationID) {
		return MarkDecision{}, ErrLeaseLost
	}
	write, err := RoleTurnWrite(log.Subject, RoleTurn{Kind: TurnCommit, ActivationID: activationID}, fence.Sequence)
	return MarkDecision{Write: &write}, err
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

var bindingRefusals = []RefusalReason{ReasonSessionStopped, ReasonUnclaimed, ReasonHolderLapsed, ReasonNoSourceSession, ReasonTooLarge}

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
			c.fail("a refused binding holds a refusal session_stopped, unclaimed, holder_lapsed, no_source_session or too_large")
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
