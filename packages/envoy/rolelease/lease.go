package rolelease

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const recordTimeLayout = "2006-01-02T15:04:05.000000000Z"

// RecordTime is a time as a role-lease record holds it: RFC 3339 in UTC with exactly nine
// fraction digits, so every time encodes to the same length. It holds times from 1970 to 9999.
type RecordTime time.Time

func (t RecordTime) valid() bool {
	year := time.Time(t).UTC().Year()
	return year >= 1970 && year <= 9999
}

// MarshalText encodes the time in UTC.
func (t RecordTime) MarshalText() ([]byte, error) {
	if !t.valid() {
		return nil, fmt.Errorf("%s is not a time from 1970 to 9999", time.Time(t))
	}
	return []byte(time.Time(t).UTC().Format(recordTimeLayout)), nil
}

// UnmarshalText decodes exactly the text that MarshalText encodes, and refuses every other text of
// the same time.
func (t *RecordTime) UnmarshalText(text []byte) error {
	parsed, err := time.Parse(recordTimeLayout, string(text))
	if err != nil {
		return err
	}
	canonical, err := RecordTime(parsed).MarshalText()
	if err != nil {
		return err
	}
	if string(canonical) != string(text) {
		return fmt.Errorf("%q is not the canonical text %q of its time", text, canonical)
	}
	*t = RecordTime(parsed)
	return nil
}

// Lease is the strict value of the key lease.<generation>.<role>: Activating, Active, Active beside
// Undecided, or Undecided alone. Activating grants no holder, epoch or position authority; only Active
// does. Undecided alone is no lease, grants no epoch and proves nothing. Generation
// and Role repeat the key's tokens, and a value whose tokens differ from its key's refuses.
type Lease struct {
	Generation uint64      `json:"generation"`
	Role       string      `json:"role"`
	Activating *Activating `json:"activating,omitzero"`
	Active     *Active     `json:"active,omitzero"`
	Undecided  *Undecided  `json:"undecided,omitzero"`
}

// Undecided marks a role that no recovery could decide, because no build reads one message: the copy at
// Sequence of the mailbox stream, or an old-lane message of the notification stream that the look for a
// staged or imported copy met. StreamID says which. While the mark stands, both of the role's paths are
// closed. PossibleLoss is whether a recovery that set or carried the mark can have lost a record. Once
// true it stays true, since the role is then decided as in such a recovery.
type Undecided struct {
	StreamID     string `json:"stream_id"`
	Sequence     uint64 `json:"sequence"`
	PossibleLoss bool   `json:"possible_loss"`
}

// Mover names who prepared an Activating lease: the operator's cohort cut or the role service's
// first-use move. Both commit under the same conditions.
type Mover string

// The two movers.
const (
	MoverOperator Mover = "operator"
	MoverFirstUse Mover = "first_use"
)

// ActivationPhase is the phase of an Activating lease.
type ActivationPhase string

// The phases of an Activating lease. Prepared holds no quiescence fact; Quiesced holds the
// boundary, the legacy-base reference and one kind of quiesced evidence. The other two are no move's: a
// recovery holds Guard on a role with no lease, so that no old-path turn is admitted while it reads
// what the role had, and Unleased on the same role once it has decided that the role keeps no lease.
const (
	PhasePrepared ActivationPhase = "prepared"
	PhaseQuiesced ActivationPhase = "quiesced"
	PhaseGuard    ActivationPhase = "guard"
	PhaseUnleased ActivationPhase = "unleased"
)

// MaxRecoveryIDBytes is the longest recovery id that a lease names. The longest that a start's raise
// writes is lease-bucket:<serving stamp>:<token>, 258 bytes. The generation object accepts longer ones, so
// CaptureRecovery refuses such an id before the recovery writes anything.
const MaxRecoveryIDBytes = 320

// RecoveryRef names one recovery: the generation that it recovers into, and the recovery id of that
// generation's object, byte for byte. Two recoveries are the same only where both members are equal,
// since a later generation can be given the id of an earlier one again. Kept is the recovery's own
// result on what its cause kept (RecoveryEvidence): false where it can have lost records. It is no part
// of the name.
type RecoveryRef struct {
	Generation uint64 `json:"generation"`
	RecoveryID string `json:"recovery_id"`
	Kept       bool   `json:"kept"`
}

// Activating is a lease that a move prepared: its activation id, the absolute deadline after
// which it cannot commit, its mover and its phase. A recovery's guard has no mover and no deadline.
// It names the time that it was stored in GuardedAt and its recovery in Recovery, and the activation id
// is one that the guard's create drew: every helper of the recovery imports the role under it.
type Activating struct {
	ActivationID string          `json:"activation_id"`
	Deadline     RecordTime      `json:"deadline,omitzero"`
	Mover        Mover           `json:"mover,omitzero"`
	Phase        ActivationPhase `json:"phase"`
	GuardedAt    RecordTime      `json:"guarded_at,omitzero"`
	Recovery     *RecoveryRef    `json:"recovery,omitzero"`
	Quiesced     *Quiesced       `json:"quiesced,omitzero"`
}

// StreamPosition is a sequence of one stream identity.
type StreamPosition struct {
	StreamID string `json:"stream_id"`
	Sequence uint64 `json:"sequence"`
}

// LegacyBase is the legacy-base reference of a move: the revision of the role's envoy_roles claim
// key that the move read or wrote, and whether the key was absent at that revision. In the
// listener-drain arm it is the claim reset's answer; in the no-writer arm it is the final leader
// read of the claim key.
type LegacyBase struct {
	Revision uint64 `json:"revision"`
	Absent   bool   `json:"absent"`
}

// Quiesced is the quiesced state of an Activating lease: the move's source-complete boundary B,
// the legacy-base reference, the acknowledgement of the move's fence on the role's fence subject,
// and exactly one of the two kinds of quiesced evidence.
type Quiesced struct {
	Boundary      StreamPosition `json:"boundary"`
	LegacyBase    LegacyBase     `json:"legacy_base"`
	FenceAck      StreamPosition `json:"fence_ack"`
	ListenerDrain *ListenerDrain `json:"listener_drain,omitzero"`
	NoWriter      *NoWriter      `json:"no_writer,omitzero"`
}

// ListenerDrain is the listener-drain evidence: the sequence of the CONTROL head in the one
// last-per-subject answer that showed the drain set complete.
type ListenerDrain struct {
	DrainAnswer uint64 `json:"drain_answer"`
}

// NoWriter is the no-writer evidence of the listener-free arm: the legacyRoleRoute setting as
// read at the move, and whether the claim snapshot follows both new CONTROL-cutoff termination
// rounds. The commit decision, not the codec, refuses a true route or uncertified rounds.
type NoWriter struct {
	LegacyRoleRoute bool `json:"legacy_role_route"`
	RoundsCertified bool `json:"rounds_certified"`
}

// Side is the adapter side that serves a role.
type Side string

// The two adapter sides.
const (
	SideListener    Side = "listener"
	SideRoleService Side = "role_service"
)

// Active is the lease state that grants holder authority. Its pair is one of the key's generation, with
// a count in that generation's range: an activation, a claim and a generation copy each write it so. A
// vacant lease has no Holder and keeps the count that its release set. SideSeq counts adapter cuts, and AdapterCut is
// the typed canonical-mailbox barrier of the latest one: present exactly when SideSeq is above 0.
// The barrier supplies no receipt and no read floor. Recovered names the last recovery whose import of
// the role is complete: the write that clears a recovery's pending import sets it, and a helper leaves
// out the scan of the old path only where it names that helper's own recovery.
type Active struct {
	Holder             *Holder                 `json:"holder,omitzero"`
	Pair               Pair                    `json:",embed"`
	Side               Side                    `json:"side"`
	SideSeq            uint64                  `json:"side_seq"`
	AdapterCut         *AdapterCut             `json:"adapter_cut,omitzero"`
	LegacyConservative bool                    `json:"legacy_conservative"`
	PendingBoundary    *PendingBoundary        `json:"pending_boundary,omitzero"`
	PendingImport      *ImportDescriptor       `json:"pending_import,omitzero"`
	Recovered          *RecoveryRef            `json:"recovered,omitzero"`
	SweepWatermark     *StreamPosition         `json:"sweep_watermark,omitzero"`
	OwedLinks          []OwedLink              `json:"owed_links,omitzero"`
	Projects           map[string]ProjectState `json:"projects"`
}

// OwedLink is a claim's note that the succession link from the session that took the role back to the one
// that held it is not decided yet. Every later write of the lease keeps it until the link is written or
// refused.
type OwedLink struct {
	Successor   string     `json:"successor"`
	Predecessor string     `json:"predecessor"`
	ClaimedAt   RecordTime `json:"claimed_at"`
}

// MaxOwedLinks is the most notes of owed links that one lease holds. Notes pile up only while the
// succession bucket refuses links, and a lease has to stay below the size of one message. Only a take from
// another session owes a link, so a release, a reap and a claim by the holder's own session never meet the
// bound.
const MaxOwedLinks = 16

// ErrOwedLinksFull refuses a take from another session on a lease that already holds MaxOwedLinks notes.
// The take writes nothing at all, its mark in the holder's suspend record included, and its claim is
// answered unavailable.
var ErrOwedLinksFull = errors.New("rolelease: the lease already owes the most succession links that it holds")

// RoomForOwedLink is ErrOwedLinksFull where the lease holds no room for the note of one more take. A take
// asks it before its first write, since the mark in the suspend record comes before the lease.
func (a *Active) RoomForOwedLink() error {
	if len(a.OwedLinks) >= MaxOwedLinks {
		return fmt.Errorf("%w: %d", ErrOwedLinksFull, len(a.OwedLinks))
	}
	return nil
}

// UnknownContext is what a lease states for the live-push context of a holder that a first move took
// from the old claim, which names none. Only DecideCommit writes it, and the holder's next claim
// replaces it with that claim's context and keeps the pair.
const UnknownContext = "unknown"

// Holder is the holder of an Active lease: its session, its stable process identity (empty for
// an empty-id process of the session), the live-push context of its latest claim or UnknownContext, what
// that context sees, the time of its last granted claim, and its hand-back mark. Context is nil exactly
// where the live-push context is unknown.
type Holder struct {
	Session          string       `json:"session"`
	ClientInstanceID string       `json:"client_instance_id"`
	LivePushContext  string       `json:"live_push_context"`
	Context          *HolderScope `json:"context,omitzero"`
	ClaimedAt        RecordTime   `json:"claimed_at"`
	HandBack         *HandBack    `json:"hand_back,omitzero"`
}

// MaxContextScopeBytes is the longest scope text of a context that a lease records.
const MaxContextScopeBytes = 64

// HolderScope is what decides what a context sees, as its authenticated claim showed it: the scope, the
// read-only flag and the projects, each once and in bytewise order. The context's id is a digest that
// covers them and the session, so they never change for one id.
type HolderScope struct {
	Scope    string   `json:"scope"`
	ReadOnly bool     `json:"read_only"`
	Projects []string `json:"projects"`
}

// NewHolderScope returns the scope of a context of session as a lease records it, and the context's id. It
// refuses what no lease records.
func NewHolderScope(session, scope string, readOnly bool, projects []string) (string, HolderScope, error) {
	recorded := HolderScope{Scope: scope, ReadOnly: readOnly, Projects: slices.Compact(slices.Sorted(slices.Values(projects)))}
	if recorded.Projects == nil {
		recorded.Projects = []string{}
	}
	id, err := native.ContextID(session, scope, readOnly, recorded.Projects)
	if err == nil {
		err = recorded.check(session, id)
	}
	if err != nil {
		return "", HolderScope{}, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	return id, recorded, nil
}

func (s HolderScope) check(session, context string) error {
	if !isRecordText(s.Scope) || len(s.Scope) > MaxContextScopeBytes {
		return fmt.Errorf("the scope %q is not 1 to %d bytes of plain text", s.Scope, MaxContextScopeBytes)
	}
	if len(s.Projects) > native.MarkProjectsMax {
		return fmt.Errorf("the scope names %d projects, more than %d", len(s.Projects), native.MarkProjectsMax)
	}
	for n, project := range s.Projects {
		switch {
		case !keyProjectPattern.MatchString(project):
			return fmt.Errorf("the scope names %q, which is no project key", project)
		case n > 0 && project <= s.Projects[n-1]:
			return fmt.Errorf("the scope names project %s twice or out of order", project)
		}
	}
	if id, err := native.ContextID(session, s.Scope, s.ReadOnly, s.Projects); err != nil || id != context {
		return fmt.Errorf("the context %q is not the id of its scope in session %s", context, session)
	}
	return nil
}

func checkHolderContext(session, context string, scope *HolderScope) error {
	switch known := context != UnknownContext; {
	case known && !native.ValidContextID(context):
		return fmt.Errorf("the live-push context %q is not a context id", context)
	case known != (scope != nil):
		return fmt.Errorf("the live-push context %q has a scope: %t; every context but an unknown one has it", context, scope != nil)
	case !known:
		return nil
	}
	return scope.check(session, context)
}

// PushContext returns the context whose live subject gets the holder's live push, and false while the
// lease does not know it: then nothing is pushed to a native subject for this lease.
func (h Holder) PushContext() (string, bool) {
	return h.LivePushContext, h.LivePushContext != UnknownContext
}

// HandBack is a hand-back mark with its frozen HandBackAgeBase: the last canonical server-stored
// presence time that the marking compare-and-set captured.
type HandBack struct {
	AgeBase RecordTime `json:"age_base"`
}

// AdapterCut is the typed barrier that an adapter cut records: the canonical mailbox's position
// at the cut.
type AdapterCut struct {
	Barrier StreamPosition `json:"barrier"`
}

// BoundaryPhase is the phase of a pending legacy exposure boundary.
type BoundaryPhase string

// The phases of a pending boundary: the old exposure gate closed, the registered issuers drained,
// and the leader upper sequence L captured with its stream identity.
const (
	BoundaryGateClosed BoundaryPhase = "gate_closed"
	BoundaryDrained    BoundaryPhase = "drained"
	BoundaryCaptured   BoundaryPhase = "captured"
)

// PendingBoundary is the pending legacy exposure boundary: its id, its phase and, once captured,
// L with its stream identity. It stands only while legacy conservatism holds.
type PendingBoundary struct {
	ID       string          `json:"id"`
	Phase    BoundaryPhase   `json:"phase"`
	Captured *StreamPosition `json:"captured,omitzero"`
}

// ImportDescriptor is the pending import descriptor of a committed move: its activation id,
// boundary B, legacy-base reference and the id of the role's scan. Recovery names the recovery that
// committed the import, and is nil for a move's. It alone tells the two apart: both have a fence and a
// mark of their activation, and an activation id says nothing of who drew it.
type ImportDescriptor struct {
	ActivationID string         `json:"activation_id"`
	Boundary     StreamPosition `json:"boundary"`
	LegacyBase   LegacyBase     `json:"legacy_base"`
	ScanID       string         `json:"scan_id"`
	Recovery     *RecoveryRef   `json:"recovery,omitzero"`
}

// ProjectState is one project's evidence on an Active lease: its handled position, its expiry
// floor, the stream identity of its exposure coordinates, E (exposed through), K (uncertain
// through), the latest input owner O, at most one pending slot and at most one retention
// descriptor.
type ProjectState struct {
	Handled          uint64               `json:"handled"`
	Floor            uint64               `json:"floor"`
	StreamID         string               `json:"stream_id"`
	ExposedThrough   uint64               `json:"exposed_through"`
	UncertainThrough uint64               `json:"uncertain_through"`
	Owner            *InputOwner          `json:"owner,omitzero"`
	Pending          *PendingSlot         `json:"pending,omitzero"`
	Retention        *RetentionDescriptor `json:"retention,omitzero"`
}

// InputOwner is O, the latest input claim's owner with its immutable binding: owner session,
// process, holder pair, attempt id, publication id, role, project and the mailbox position of the
// claimed copy.
type InputOwner struct {
	Session          string `json:"session"`
	ClientInstanceID string `json:"client_instance_id"`
	Pair             Pair   `json:",embed"`
	AttemptID        string `json:"attempt_id"`
	PublicationID    string `json:"publication_id"`
	Role             string `json:"role"`
	Project          string `json:"project"`
	StreamID         string `json:"stream_id"`
	Sequence         uint64 `json:"sequence"`
}

// PendingSlot is a project's one pending decision: exactly one of an expiry or loss notice and a
// recipient refusal.
type PendingSlot struct {
	Notice  *PendingNotice  `json:"notice,omitzero"`
	Refusal *PendingRefusal `json:"refusal,omitzero"`
}

// NoticeReason is the committed sender reason of a pending notice.
type NoticeReason string

// The reasons of a pending notice.
const (
	NoticeExpired NoticeReason = "expired"
	NoticeLost    NoticeReason = "lost"
)

// ReadState is the frozen read-state classification of a pending notice.
type ReadState string

// The two classifications: known unread, and unknown.
const (
	ReadUnread  ReadState = "unread"
	ReadUnknown ReadState = "unknown"
)

// PendingNotice is a committed expiry or loss decision waiting for its marker and notice: the
// publication, its publication digest, which gives the marker its id once the send's record and
// copy are gone, the id-hash of the send's admission key, its sequence, the committed reason, the
// frozen read state, the notice's 128-bit nonce and the stream identity of the current history
// that holds its evidence. The lost notice of a SEND record that stored no copy names sequence 0
// and unknown read state; no other notice names sequence 0.
type PendingNotice struct {
	PublicationID    string       `json:"publication_id"`
	Digest           string       `json:"publication_digest"`
	IDHash           string       `json:"id_hash"`
	Sequence         uint64       `json:"sequence"`
	Reason           NoticeReason `json:"reason"`
	ReadState        ReadState    `json:"read_state"`
	Nonce            string       `json:"nonce"`
	EvidenceStreamID string       `json:"evidence_stream_id"`
}

// PendingRefusal is a recipient refusal installed as the project's pending decision: the refused
// copy's publication id, digest and id-hash, as a pending notice holds them, and its committed
// identity, the stream identity, the mailbox subject and the sequence that DeadLetterIdentity
// names, the recipient's reason, the 128-bit nonce, and the holder session and pair that refused
// it, which its dead-letter record names after any later holder change, release or generation. Subject is the
// role mailbox subject of the lease's role and the project. Holder is empty, with a zero pair,
// where a recovery found the refusal and no surviving write names its holder; Reason can be empty
// there too. Evidence, zero when absent, is the current-history lost marker that a recovery stored
// for a refused copy that vanished beyond the recovered tail, named as a record names its copy, by
// the stream identity stored with the marker; where it is set, the refusal's position move passes
// the marker's sequence, and the dead-letter record still names the refused copy's committed
// identity.
type PendingRefusal struct {
	PublicationID string         `json:"publication_id"`
	Digest        string         `json:"publication_digest"`
	IDHash        string         `json:"id_hash"`
	StreamID      string         `json:"stream_id"`
	Subject       string         `json:"subject"`
	Sequence      uint64         `json:"sequence"`
	Reason        string         `json:"reason,omitzero"`
	Nonce         string         `json:"nonce"`
	Holder        string         `json:"holder,omitzero"`
	Pair          Pair           `json:",embed"`
	Evidence      StreamPosition `json:"evidence,omitzero"`
}

// RetentionDescriptor covers the exact interval (From, Through] of one stream identity, named by
// its range identity, the shared native.GapRangeDigest of the project's role mailbox subject, the
// stream identity and the interval. The codec refuses any other range identity.
type RetentionDescriptor struct {
	From     uint64 `json:"from"`
	Through  uint64 `json:"through"`
	StreamID string `json:"stream_id"`
	RangeID  string `json:"range_id"`
}

// SweepWatermarkFor returns the role-wide sweep watermark under the mailbox stream identity
// streamID: 0 when the lease holds none, and 0 when it names another stream identity.
func (a *Active) SweepWatermarkFor(streamID string) uint64 {
	if a.SweepWatermark == nil || a.SweepWatermark.StreamID != streamID {
		return 0
	}
	return a.SweepWatermark.Sequence
}

// Key returns the key lease.<generation>.<role> that the lease names.
func (l Lease) Key() (string, error) {
	return LeaseKey(l.Generation, l.Role)
}

// DecodeLease strictly decodes the value of a lease key. Every malformed, incomplete or mixed
// value, and every value whose generation or role differs from its key's, refuses with a
// *DecodeError of KindLease.
func DecodeLease(key string, value []byte) (Lease, error) {
	info, err := ParseKey(key)
	if err != nil {
		return Lease{}, err
	}
	if info.Kind != KindLease {
		return Lease{}, malformed(KindLease, key, "the key is a %s key, not a lease key", info.Kind)
	}
	var lease Lease
	if err := decodeRecord(KindLease, key, value, &lease); err != nil {
		return Lease{}, err
	}
	if lease.Generation != info.Generation || lease.Role != info.Role {
		return Lease{}, malformed(KindLease, key, "the value names generation %d and role %q", lease.Generation, lease.Role)
	}
	if err := lease.check(key); err != nil {
		return Lease{}, err
	}
	return lease, nil
}

// EncodeLease encodes a lease after the checks that DecodeLease makes, so no writer stores a
// value that a reader refuses.
func EncodeLease(lease Lease) ([]byte, error) {
	key, err := lease.Key()
	if err != nil {
		return nil, malformed(KindLease, "", "the lease names no lease key: %w", err)
	}
	if err := lease.check(key); err != nil {
		return nil, err
	}
	value, err := encodeCanonical(lease)
	if err != nil {
		return nil, malformed(KindLease, key, "%w", err)
	}
	return value, nil
}

type leaseCheck struct {
	key   string
	lease *Lease
}

func (c leaseCheck) refuse(format string, args ...any) error {
	return malformed(KindLease, c.key, format, args...)
}

func (c leaseCheck) counter(member string, value uint64) error {
	return checkCounter(KindLease, c.key, member, value)
}

func (c leaseCheck) time(member string, t RecordTime) error {
	if !t.valid() {
		return c.refuse("member %q is %s, not a time from 1970 to 9999", member, time.Time(t))
	}
	return nil
}

func (c leaseCheck) position(member string, p StreamPosition) error {
	if !isStreamID(p.StreamID) {
		return c.refuse("member %q names stream identity %q, not 32 lowercase hex characters", member, p.StreamID)
	}
	return c.counter(member+"/sequence", p.Sequence)
}

func (l *Lease) check(key string) error {
	c := leaseCheck{key: key, lease: l}
	if l.Generation == 0 || l.Generation > MaxGeneration {
		return c.refuse("the generation %d is not from 1 to 2^26-1", l.Generation)
	}
	if u := l.Undecided; u != nil {
		if err := c.position("undecided", StreamPosition{StreamID: u.StreamID, Sequence: u.Sequence}); err != nil {
			return err
		}
		if u.Sequence == 0 {
			return c.refuse("the undecided mark names sequence 0")
		}
	}
	switch {
	case l.Activating != nil && l.Active != nil:
		return c.refuse("the value is both Activating and Active")
	case l.Activating != nil && l.Undecided != nil:
		return c.refuse("an Activating value holds an undecided mark")
	case l.Activating != nil:
		return c.activating(l.Activating)
	case l.Active != nil:
		return c.active(l.Active)
	case l.Undecided != nil:
		return nil
	default:
		return c.refuse("the value is none of Activating, Active and Undecided")
	}
}

func (c leaseCheck) activating(a *Activating) error {
	if !isNonce(a.ActivationID) {
		return c.refuse("the activation id %q is not 32 lowercase hex characters", a.ActivationID)
	}
	if a.Phase == PhaseGuard || a.Phase == PhaseUnleased {
		switch {
		case a.Mover != "" || !time.Time(a.Deadline).IsZero() || a.Quiesced != nil:
			return c.refuse("a recovery's guard names a mover, a deadline or quiescence facts")
		case a.Recovery == nil:
			return c.refuse("a recovery's guard names no recovery")
		case a.Recovery.Generation != c.lease.Generation:
			return c.refuse("the guard is of a recovery into generation %d", a.Recovery.Generation)
		}
		if err := c.recovery("activating/recovery", a.Recovery); err != nil {
			return err
		}
		return c.time("activating/guarded_at", a.GuardedAt)
	}
	if !time.Time(a.GuardedAt).IsZero() || a.Recovery != nil {
		return c.refuse("a move's lease holds a guard's time or recovery")
	}
	if err := c.time("activating/deadline", a.Deadline); err != nil {
		return err
	}
	if a.Mover != MoverOperator && a.Mover != MoverFirstUse {
		return c.refuse("the mover %q is neither %q nor %q", a.Mover, MoverOperator, MoverFirstUse)
	}
	switch a.Phase {
	case PhasePrepared:
		if a.Quiesced != nil {
			return c.refuse("a prepared lease holds quiescence facts")
		}
		return nil
	case PhaseQuiesced:
		if a.Quiesced == nil {
			return c.refuse("a quiesced lease holds no quiescence facts")
		}
		return c.quiesced(a.Quiesced)
	default:
		return c.refuse("the phase %q is none of %q, %q, %q and %q", a.Phase, PhasePrepared, PhaseQuiesced, PhaseGuard, PhaseUnleased)
	}
}

func (c leaseCheck) recovery(member string, r *RecoveryRef) error {
	switch {
	case r == nil:
		return nil
	case r.Generation == 0 || r.Generation > c.lease.Generation:
		return c.refuse("member %q names generation %d in a lease of generation %d", member, r.Generation, c.lease.Generation)
	case !isRecoveryID(r.RecoveryID):
		return c.refuse("member %q names no recovery id of 1 to %d bytes of plain text", member, MaxRecoveryIDBytes)
	}
	return nil
}

func (c leaseCheck) quiesced(q *Quiesced) error {
	if err := c.position("quiesced/boundary", q.Boundary); err != nil {
		return err
	}
	if err := c.counter("quiesced/legacy_base/revision", q.LegacyBase.Revision); err != nil {
		return err
	}
	if err := c.position("quiesced/fence_ack", q.FenceAck); err != nil {
		return err
	}
	switch {
	case q.ListenerDrain != nil && q.NoWriter != nil:
		return c.refuse("the quiesced evidence is of both kinds")
	case q.ListenerDrain != nil:
		return c.counter("quiesced/listener_drain/drain_answer", q.ListenerDrain.DrainAnswer)
	case q.NoWriter != nil:
		return nil
	default:
		return c.refuse("the quiesced state holds no quiesced evidence")
	}
}

func (c leaseCheck) active(a *Active) error {
	if a.Pair.Generation != c.lease.Generation {
		return c.refuse("the holder generation %d is not the key's generation %d", a.Pair.Generation, c.lease.Generation)
	}
	if err := CheckPair(a.Pair); err != nil {
		return c.refuse("the lease's pair: %w", err)
	}
	if a.Holder != nil {
		if err := c.holder(a.Holder); err != nil {
			return err
		}
	}
	if a.Side != SideListener && a.Side != SideRoleService {
		return c.refuse("the side %q is neither %q nor %q", a.Side, SideListener, SideRoleService)
	}
	if err := c.counter("active/side_seq", a.SideSeq); err != nil {
		return err
	}
	switch {
	case a.SideSeq == 0 && a.AdapterCut != nil:
		return c.refuse("an adapter cut stands at side sequence 0")
	case a.SideSeq > 0 && a.AdapterCut == nil:
		return c.refuse("side sequence %d stands with no adapter cut", a.SideSeq)
	case a.AdapterCut != nil:
		if err := c.position("active/adapter_cut/barrier", a.AdapterCut.Barrier); err != nil {
			return err
		}
	}
	if a.PendingBoundary != nil {
		if err := c.boundary(a.PendingBoundary, a.LegacyConservative); err != nil {
			return err
		}
	}
	if d := a.PendingImport; d != nil {
		if !isNonce(d.ActivationID) {
			return c.refuse("the pending import's activation id %q is not 32 lowercase hex characters", d.ActivationID)
		}
		if !isNonce(d.ScanID) {
			return c.refuse("the pending import's scan id %q is not 32 lowercase hex characters", d.ScanID)
		}
		if err := c.position("active/pending_import/boundary", d.Boundary); err != nil {
			return err
		}
		if err := c.counter("active/pending_import/legacy_base/revision", d.LegacyBase.Revision); err != nil {
			return err
		}
		if err := c.recovery("active/pending_import/recovery", d.Recovery); err != nil {
			return err
		}
	}
	if err := c.recovery("active/recovered", a.Recovered); err != nil {
		return err
	}
	if a.SweepWatermark != nil {
		if err := c.position("active/sweep_watermark", *a.SweepWatermark); err != nil {
			return err
		}
	}
	if err := c.owedLinks(a.OwedLinks); err != nil {
		return err
	}
	for project, state := range a.Projects {
		if err := c.project(a, project, state); err != nil {
			return err
		}
	}
	return nil
}

func (c leaseCheck) holder(h *Holder) error {
	if !native.ValidNativeSessionID(h.Session) {
		return c.refuse("the holder session %q is not a session id", h.Session)
	}
	if !isClientInstanceID(h.ClientInstanceID) {
		return c.refuse("the holder's client_instance_id %q is not a process identity", h.ClientInstanceID)
	}
	if err := checkHolderContext(h.Session, h.LivePushContext, h.Context); err != nil {
		return c.refuse("the holder: %w", err)
	}
	if err := c.time("active/holder/claimed_at", h.ClaimedAt); err != nil {
		return err
	}
	if h.HandBack != nil {
		return c.time("active/holder/hand_back/age_base", h.HandBack.AgeBase)
	}
	return nil
}

func (c leaseCheck) owedLinks(links []OwedLink) error {
	switch {
	case links != nil && len(links) == 0:
		return c.refuse("the list of owed links is empty; a lease that owes none omits it")
	case len(links) > MaxOwedLinks:
		return c.refuse("%w: %d", ErrOwedLinksFull, len(links))
	}
	for n, link := range links {
		if !native.ValidNativeSessionID(link.Successor) || !native.ValidNativeSessionID(link.Predecessor) || link.Successor == link.Predecessor {
			return c.refuse("the owed link from %q to %q is not between two sessions", link.Successor, link.Predecessor)
		}
		if err := c.time("active/owed_links/claimed_at", link.ClaimedAt); err != nil {
			return err
		}
		if slices.ContainsFunc(links[:n], func(o OwedLink) bool {
			return o.Successor == link.Successor && o.Predecessor == link.Predecessor && time.Time(o.ClaimedAt).Equal(time.Time(link.ClaimedAt))
		}) {
			return c.refuse("the owed link from %s to %s stands twice for one claim", link.Successor, link.Predecessor)
		}
	}
	return nil
}

func (c leaseCheck) boundary(b *PendingBoundary, conservative bool) error {
	if !conservative {
		return c.refuse("a pending boundary stands without legacy conservatism")
	}
	if !isNonce(b.ID) {
		return c.refuse("the pending boundary id %q is not 32 lowercase hex characters", b.ID)
	}
	switch b.Phase {
	case BoundaryGateClosed, BoundaryDrained:
		if b.Captured != nil {
			return c.refuse("a pending boundary in phase %q holds a captured L", b.Phase)
		}
		return nil
	case BoundaryCaptured:
		if b.Captured == nil {
			return c.refuse("a captured pending boundary holds no L")
		}
		return c.position("active/pending_boundary/captured", *b.Captured)
	default:
		return c.refuse("the pending boundary phase %q is unknown", b.Phase)
	}
}

func (c leaseCheck) project(a *Active, project string, s ProjectState) error {
	at := "active/projects/" + project
	if !isProjectToken(project) {
		return c.refuse("%q is not a project key", project)
	}
	for _, counter := range [...]struct {
		member string
		value  uint64
	}{{"handled", s.Handled}, {"floor", s.Floor}, {"exposed_through", s.ExposedThrough}, {"uncertain_through", s.UncertainThrough}} {
		if err := c.counter(at+"/"+counter.member, counter.value); err != nil {
			return err
		}
	}
	if !isStreamID(s.StreamID) {
		return c.refuse("project %s names stream identity %q, not 32 lowercase hex characters", project, s.StreamID)
	}
	if o := s.Owner; o != nil {
		if err := c.owner(a, project, s, o); err != nil {
			return err
		}
	}
	if p := s.Pending; p != nil {
		if err := c.pending(a, project, p); err != nil {
			return err
		}
	}
	if d := s.Retention; d != nil {
		if err := c.counter(at+"/retention/through", d.Through); err != nil {
			return err
		}
		if d.From >= d.Through {
			return c.refuse("project %s's retention descriptor covers the empty interval (%d, %d]", project, d.From, d.Through)
		}
		if !isStreamID(d.StreamID) {
			return c.refuse("project %s's retention descriptor names stream identity %q", project, d.StreamID)
		}
		subject, err := roleMailbox(c.lease.Role, project)
		if err != nil {
			return c.refuse("project %s's retention descriptor names no role mailbox: %w", project, err)
		}
		rangeID, err := native.GapRangeDigest(subject, d.StreamID, d.From, d.Through)
		if err != nil || d.RangeID != rangeID {
			return c.refuse("project %s's retention descriptor names range identity %q, not that of (%d, %d] of its mailbox and stream", project, d.RangeID, d.From, d.Through)
		}
	}
	return nil
}

func (c leaseCheck) owner(a *Active, project string, s ProjectState, o *InputOwner) error {
	switch h := a.Holder; {
	case h == nil:
		return c.refuse("project %s holds an input owner on a vacant lease", project)
	case o.Session != h.Session || o.ClientInstanceID != h.ClientInstanceID || o.Pair != a.Pair:
		return c.refuse("project %s's input owner is not the holder at the lease's pair", project)
	}
	if !isRecordText(o.AttemptID) {
		return c.refuse("project %s's input owner has attempt id %q", project, o.AttemptID)
	}
	if !isRecordText(o.PublicationID) {
		return c.refuse("project %s's input owner has publication id %q", project, o.PublicationID)
	}
	if o.Role != c.lease.Role || o.Project != project {
		return c.refuse("project %s's input owner binds role %q and project %q", project, o.Role, o.Project)
	}
	if o.StreamID != s.StreamID {
		return c.refuse("project %s's input owner binds stream identity %q, not the exposure's %q", project, o.StreamID, s.StreamID)
	}
	if o.Sequence == 0 || o.Sequence > s.ExposedThrough {
		return c.refuse("project %s's input owner binds sequence %d, not from 1 to E %d", project, o.Sequence, s.ExposedThrough)
	}
	return nil
}

func (c leaseCheck) pending(a *Active, project string, p *PendingSlot) error {
	switch {
	case p.Notice != nil && p.Refusal != nil:
		return c.refuse("project %s's pending slot holds both a notice and a refusal", project)
	case p.Notice != nil:
		n := p.Notice
		if !isRecordText(n.PublicationID) {
			return c.refuse("project %s's pending notice has publication id %q", project, n.PublicationID)
		}
		if err := c.slotIdentity(project, n.Digest, n.IDHash); err != nil {
			return err
		}
		switch {
		case n.Sequence == 0 && n.Reason != NoticeLost:
			return c.refuse("project %s's pending %s notice names sequence 0; only the lost notice of a record with no copy names none", project, n.Reason)
		case n.Sequence == 0 && n.ReadState != ReadUnknown:
			return c.refuse("project %s's lost notice of a record with no copy has read state %q, not unknown", project, n.ReadState)
		}
		if err := c.counter("active/projects/"+project+"/pending/notice/sequence", n.Sequence); err != nil {
			return err
		}
		if n.Reason != NoticeExpired && n.Reason != NoticeLost {
			return c.refuse("project %s's pending notice has reason %q", project, n.Reason)
		}
		if n.ReadState != ReadUnread && n.ReadState != ReadUnknown {
			return c.refuse("project %s's pending notice has read state %q", project, n.ReadState)
		}
		if !isNonce(n.Nonce) {
			return c.refuse("project %s's pending notice has nonce %q, not 32 lowercase hex characters", project, n.Nonce)
		}
		if !isStreamID(n.EvidenceStreamID) {
			return c.refuse("project %s's pending notice names evidence stream identity %q", project, n.EvidenceStreamID)
		}
		return nil
	case p.Refusal != nil:
		r := p.Refusal
		if !isRecordText(r.PublicationID) {
			return c.refuse("project %s's pending refusal has publication id %q", project, r.PublicationID)
		}
		if err := c.slotIdentity(project, r.Digest, r.IDHash); err != nil {
			return err
		}
		if !isStreamID(r.StreamID) {
			return c.refuse("project %s's pending refusal names stream identity %q, not 32 lowercase hex characters", project, r.StreamID)
		}
		if subject, err := roleMailbox(c.lease.Role, project); err != nil || r.Subject != subject {
			return c.refuse("project %s's pending refusal names subject %q, not the role mailbox subject of role %s and project %s", project, r.Subject, c.lease.Role, project)
		}
		if r.Sequence == 0 {
			return c.refuse("project %s's pending refusal names sequence 0", project)
		}
		if err := c.counter("active/projects/"+project+"/pending/refusal/sequence", r.Sequence); err != nil {
			return err
		}
		if !isNonce(r.Nonce) {
			return c.refuse("project %s's pending refusal has nonce %q, not 32 lowercase hex characters", project, r.Nonce)
		}
		if e := r.Evidence; e != (StreamPosition{}) {
			if e.Sequence == 0 {
				return c.refuse("project %s's pending refusal names evidence at sequence 0", project)
			}
			if err := c.position("active/projects/"+project+"/pending/refusal/evidence", e); err != nil {
				return err
			}
		}
		if r.Holder == "" && r.Pair == (Pair{}) && isPlainText(r.Reason) {
			return nil
		}
		if !isRecordText(r.Reason) {
			return c.refuse("project %s's pending refusal has reason %q", project, r.Reason)
		}
		if !native.ValidNativeSessionID(r.Holder) {
			return c.refuse("project %s's pending refusal names holder %q, not a session id", project, r.Holder)
		}
		if r.Pair.Generation > c.lease.Generation {
			return c.refuse("project %s's pending refusal names holder generation %d, above the key's generation %d", project, r.Pair.Generation, c.lease.Generation)
		}
		if err := CheckPair(r.Pair); err != nil {
			return c.refuse("project %s's pending refusal: %w", project, err)
		}
		if a.Pair.Less(r.Pair) {
			return c.refuse("project %s's pending refusal names pair %+v above the lease's pair %+v", project, r.Pair, a.Pair)
		}
		return nil
	default:
		return c.refuse("project %s's pending slot is empty", project)
	}
}

func (c leaseCheck) slotIdentity(project, digest, idHash string) error {
	if !isLowerHex(digest, 64) || !isLowerHex(idHash, 64) {
		return c.refuse("project %s's pending decision names publication digest %q and id-hash %q, not 64 lowercase hex characters each", project, digest, idHash)
	}
	return nil
}

func isStreamID(s string) bool { return isLowerHex(s, 32) }

func isNonce(s string) bool { return isLowerHex(s, 32) }

func isClientInstanceID(id string) bool {
	return len(id) <= native.PresenceClientInstanceIDMaxBytes && isPlainText(id)
}

func isRecordText(s string) bool { return s != "" && isPlainText(s) }

func isRecoveryID(s string) bool { return isRecordText(s) && len(s) <= MaxRecoveryIDBytes }

func isPlainText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}
