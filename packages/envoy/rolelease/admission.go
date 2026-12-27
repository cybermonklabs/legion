package rolelease

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// SendState is the persistence state of a SEND admission record, apart from its wire answer.
type SendState string

// The states of a SEND record. An accepting record holds its message, canonical or inside its
// legacy action; a stored or settled record holds its copy's stream identity, sequence and stored
// time instead. An uncertain record is a legacy action whose execution may have stored a copy. A
// refused record holds its refusal. An ended record is the old-record end, answered refused with
// the reason lost.
const (
	SendAccepting SendState = "accepting"
	SendStored    SendState = "stored"
	SendSettled   SendState = "settled"
	SendUncertain SendState = "uncertain"
	SendRefused   SendState = "refused"
	SendEnded     SendState = "ended"
)

// AdmissionPath is a SEND record's immutable admission path.
type AdmissionPath string

// A leased role's send takes the canonical mailbox; only confirmed no-lease authority takes the
// listener action.
const (
	PathCanonical AdmissionPath = "canonical"
	PathAction    AdmissionPath = "action"
)

// CallerKind is the kind of a verified caller.
type CallerKind string

// The kinds of a verified sending caller.
const (
	CallerSession  CallerKind = "session"
	CallerDispatch CallerKind = "dispatch"
	CallerDaemon   CallerKind = "daemon"
	CallerOperator CallerKind = "operator"
)

// SenderRoute is how a send reached the role service: from its caller itself, or delegated by an
// outer listener.
type SenderRoute string

// The routes of a verified send.
const (
	RouteDirect   SenderRoute = "direct"
	RouteListener SenderRoute = "listener"
)

// SendingCaller is the verified sending caller that a SEND record and a stored-role wrapper keep:
// the kind, identity and session of the delegated caller where a listener delegates, otherwise of
// the caller, with no process, no listener and no credential. A session caller names its session.
type SendingCaller struct {
	Kind     CallerKind
	Identity string
	Session  string
}

// ExecutorIdentity is the identity of the executor that won a CONTROL record's executor-start
// claim: its verified kind and identity, its session, which a session executor names and a listener
// leaves empty, and as Process the executor instance id that it states in its start request.
type ExecutorIdentity struct {
	Kind     CallerKind
	Identity string
	Session  string
	Process  string
}

// Outcome is the outcome of a role send's answer. A record holds delivered, stored or refused;
// unavailable is never recorded.
type Outcome string

// The outcomes of a role send's answer.
const (
	OutcomeDelivered   Outcome = "delivered"
	OutcomeStored      Outcome = "stored"
	OutcomeRefused     Outcome = "refused"
	OutcomeUnavailable Outcome = "unavailable"
)

// RefusalReason is the reason of a refused role send.
type RefusalReason string

// The reasons of a refused role send. A holder_lapsed refusal names the holder, and a
// session_stopped one names it unless the role had none. A too_large refusal is of a send whose
// message, with the headers of its copy, passes a limit of the stream or the server.
const (
	ReasonSessionStopped  RefusalReason = "session_stopped"
	ReasonUnclaimed       RefusalReason = "unclaimed"
	ReasonHolderLapsed    RefusalReason = "holder_lapsed"
	ReasonLost            RefusalReason = "lost"
	ReasonSenderMismatch  RefusalReason = "sender_mismatch"
	ReasonForbiddenCaller RefusalReason = "forbidden_caller"
	ReasonForbiddenMode   RefusalReason = "forbidden_mode"
	ReasonNoSourceSession RefusalReason = "no_source_session"
	ReasonTooLarge        RefusalReason = "too_large"
)

var refusalReasons = []RefusalReason{ReasonSessionStopped, ReasonUnclaimed, ReasonHolderLapsed, ReasonLost, ReasonSenderMismatch, ReasonForbiddenCaller, ReasonForbiddenMode, ReasonNoSourceSession, ReasonTooLarge}

func reasonNamesHolder(reason RefusalReason) bool {
	return reason == ReasonSessionStopped || reason == ReasonHolderLapsed
}

// HolderState is a role holder's presence state as an answer names it.
type HolderState string

// The holder states.
const (
	HolderLive         HolderState = "live"
	HolderUnresponsive HolderState = "unresponsive"
	HolderGone         HolderState = "gone"
	HolderStopped      HolderState = "stopped"
)

// HolderSnapshot is the holder that an answer, a binding or a legacy action names, as the send's
// decision read it: its session, its process (the client_instance_id, empty for an empty-id
// process), its holder_state, and its epoch pair, zero for a holder that no lease holds. The holder
// that a role's first lease takes over has count 0 in a generation above 0. A retry answers the
// pair recorded here, whatever pair the lease holds by then.
type HolderSnapshot struct {
	Session string
	Process string
	State   HolderState
	Pair    Pair
}

// SelectedAnswer is a recorded answer: delivered with the holder, stored, or refused with its
// reason and, for session_stopped and holder_lapsed, the holder.
type SelectedAnswer struct {
	Outcome Outcome
	Reason  RefusalReason
	Holder  *HolderSnapshot
}

// StoredCopy names a role copy by its stream identity, sequence and server-stored time. KeepUntil
// is the copy's keep deadline where a binding or a move's foreign-copy evidence names one, and zero
// otherwise.
type StoredCopy struct {
	StreamID  string
	Sequence  uint64
	StoredAt  time.Time
	KeepUntil time.Time
}

// DaemonNotice holds the four fields that a daemon's expiry notice needs, kept until settlement,
// since the daemon keeps no copy of a notice that it sent.
type DaemonNotice struct {
	Topic     string
	Summary   string
	Payload   string
	DedupeKey string
}

// ImportAnchor is an imported copy's deadline anchor: the earliest retained source occurrence, by
// stream identity, sequence and stored time.
type ImportAnchor struct {
	StreamID string
	Sequence uint64
	StoredAt time.Time
}

// ActionKind is the kind of a legacy action.
type ActionKind string

// The kinds of a legacy action.
const (
	ActionKeep    ActionKind = "keep"
	ActionForward ActionKind = "forward"
)

// ForwardIDForm is the message id form that a legacy forward records at its creation.
type ForwardIDForm string

// Before the switch a forward takes the holder-specific ForwardMsgID; after it, role-forward:<forward
// digest>.
const (
	ForwardIDLegacy   ForwardIDForm = "legacy"
	ForwardIDPrefixed ForwardIDForm = "prefixed"
)

const prefixedForwardIDPrefix = "role-forward:"

// LegacyActionWindow is W_act, the stream's 72-hour duplicate window less 1 hour: a legacy action's
// deadline is its creation time plus this window.
const LegacyActionWindow = 71 * time.Hour

// LegacyActionDeadline is the deadline of a legacy action created at createdAt. No execution
// request is sent and no act runs at or after it.
func LegacyActionDeadline(createdAt time.Time) time.Time { return createdAt.Add(LegacyActionWindow) }

// LegacyAction is the immutable listener action of a no-lease SEND: its exact target subject,
// envelope and message id, the send's delivery mode and the holder facts observed before execution,
// with a forward's id form and the nonce suffix that a pre-emption records.
type LegacyAction struct {
	Kind        ActionKind
	Target      string
	Envelope    string
	MessageID   string
	Mode        SendMode
	Holder      *HolderSnapshot
	IDForm      ForwardIDForm
	NonceSuffix string
}

// SendRecord is the SEND arm of an admission record. OriginSubject is the subject on which the send
// was published, which its copy's publication digest covers, written at the record's first write:
// envoy.roles.v1.send.<kind>.<caller> for a direct send, the forwarding listener's subject for a
// forwarded send, and the original's origin subject for an imported record. Answer is the answer
// selected for the send, with the holder observed then, which no later write but a loss changes: at
// admission for a canonical send, by the execution for a legacy action that ran, by a binding or a
// move, and from the wrapper for a record that a recovery rebuilt. A stored or settled record with
// no Answer answers stored. Converted is a legacy action that a move turned into a canonical send
// with a positive answer; a stored value of such an action that does not say which it is reads as
// converted. Caller is absent exactly when Anchor is set, on an imported copy's record. Notice is a
// daemon send's, kept for the record's life because the daemon keeps no copy of a notice that it
// sent. Retired is the durable canonical copy that a stored or settled legacy action's old
// transport retired to, after which its old transport and notice stop. Source is what the send's
// notice prints of the message, kept once a canonical record drops the message; a legacy action
// keeps the whole envelope. Original is the send's own copy once a recovery moved Copy to the
// marker that stands in for it, or ended the record lost. MarkerOnly is a decided send whose record
// never held its own copy's place, because a recovery found the decision on an accepting record and
// that copy gone: Copy is then the marker, and Original is nil. Decision is the expiry, loss or
// refusal that ended the send's wait, absent for a handled one.
// AnsweredAt is the timestamp of the first committed conditional decision to return this outcome
// to an authorized caller, not completion or physical reply time. Missing evidence prevents purge.
type SendRecord struct {
	State         SendState
	PublicationID string
	OriginSubject string
	StatedSender  string
	SenderKind    CallerKind
	Route         SenderRoute
	Caller        *SendingCaller
	Role          string
	Project       string
	Path          AdmissionPath
	Action        *LegacyAction
	Message       string
	Copy          *StoredCopy
	Answer        *SelectedAnswer
	AnsweredAt    time.Time
	Notice        *DaemonNotice
	CreatedAt     time.Time
	WakePending   bool
	WakeID        string
	ReadUnknown   bool
	Anchor        *ImportAnchor
	Retired       *StoredCopy
	Converted     bool
	Source        *NoticeSource
	Original      *StoredCopy
	MarkerOnly    bool
	Decision      *SendDecision
}

// ControlState is the state of a CONTROL admission record.
type ControlState string

// The states of a CONTROL record. Its dispatch claim permits one dispatch and its executor-start
// claim one legacy act; a done record holds the known real result; an effect-unknown record is
// frozen and never executes again; a never-executed record is a move's close of a record with no
// won start claim.
const (
	ControlAdmitted      ControlState = "admitted"
	ControlDispatched    ControlState = "dispatched"
	ControlStarted       ControlState = "started"
	ControlDone          ControlState = "done"
	ControlEffectUnknown ControlState = "effect_unknown"
	ControlNeverExecuted ControlState = "never_executed"
)

// ControlRecord is the CONTROL arm of an admission record: the CONTROL id that its key hashes, the
// canonical command, its digest, the verified owner and scope, the original attempt id, the
// dispatch claim, the executor-start claim with the verified identity of the executor that won it,
// the known real result, and the activation id of a move's close. Only a won start claim names an
// executor. A done record can hold a move's effect-unknown close, since the original executor's
// late real result still lands over the frozen uncertain state.
type ControlRecord struct {
	ID           string
	State        ControlState
	Command      string
	Digest       string
	Owner        SendingCaller
	Scope        []string
	Role         string
	AttemptID    string
	DispatchedAt time.Time
	StartedBy    *ExecutorIdentity
	StartedAt    time.Time
	Result       string
	ClosedBy     string
}

// AdmissionRecord is the strict SEND/CONTROL union stored at adm.<generation>.<id-hash>: exactly
// one arm is set, so one id never binds both kinds.
type AdmissionRecord struct {
	Send    *SendRecord
	Control *ControlRecord
}

type admissionWire struct {
	Send    *sendWire    `json:"send,omitzero"`
	Control *controlWire `json:"control,omitzero"`
}

type sendWire struct {
	State         *string     `json:"state,omitzero"`
	PublicationID *string     `json:"publication_id,omitzero"`
	OriginSubject *string     `json:"origin_subject,omitzero"`
	StatedSender  *string     `json:"stated_sender,omitzero"`
	Sender        *senderWire `json:"sender,omitzero"`
	Caller        *callerWire `json:"caller,omitzero"`
	Role          *string     `json:"role,omitzero"`
	Project       *string     `json:"project,omitzero"`
	Path          *string     `json:"path,omitzero"`
	Action        *actionWire `json:"action,omitzero"`
	Message       *string     `json:"message,omitzero"`
	Copy          *copyWire   `json:"copy,omitzero"`
	Answer        *answerWire `json:"answer,omitzero"`
	Notice        *noticeWire `json:"daemon_notice,omitzero"`
	AnsweredAt    *string     `json:"answered_at,omitzero"`
	CreatedAt     *string     `json:"created_at,omitzero"`
	WakePending   *bool       `json:"wake_pending,omitzero"`
	WakeID        *string     `json:"wake_id,omitzero"`
	ReadState     *string     `json:"read_state,omitzero"`
	Anchor        *copyWire   `json:"import_anchor,omitzero"`
	Retired       *copyWire   `json:"retired_to,omitzero"`
	Converted     *bool       `json:"converted,omitzero"`

	Source     *noticeSourceWire `json:"notice_source,omitzero"`
	Original   *copyWire         `json:"original,omitzero"`
	MarkerOnly *bool             `json:"marker_only,omitzero"`
	Decision   *decisionWire     `json:"decision,omitzero"`
}

type senderWire struct {
	Kind  *string `json:"kind,omitzero"`
	Route *string `json:"route,omitzero"`
}

type callerWire struct {
	Kind     *string `json:"kind,omitzero"`
	Identity *string `json:"identity,omitzero"`
	Session  *string `json:"session,omitzero"`
}

type executorWire struct {
	Kind     *string `json:"kind,omitzero"`
	Identity *string `json:"identity,omitzero"`
	Session  *string `json:"session,omitzero"`
	Process  *string `json:"process,omitzero"`
}

type holderWire struct {
	Session *string `json:"session,omitzero"`
	Process *string `json:"process,omitzero"`
	State   *string `json:"holder_state,omitzero"`

	Generation *uint64 `json:"holder_generation,omitzero"`
	Epoch      *uint64 `json:"holder_epoch,omitzero"`
}

type answerWire struct {
	Outcome *string     `json:"outcome,omitzero"`
	Reason  *string     `json:"reason,omitzero"`
	Holder  *holderWire `json:"holder,omitzero"`
}

type copyWire struct {
	StreamID  *string `json:"stream_id,omitzero"`
	Sequence  *uint64 `json:"sequence,omitzero"`
	StoredAt  *string `json:"stored_at,omitzero"`
	KeepUntil *string `json:"keep_until,omitzero"`
}

type keepRule int

const (
	keepAbsent keepRule = iota
	keepOptional
	keepRequired
)

type noticeWire struct {
	Topic     *string `json:"topic,omitzero"`
	Summary   *string `json:"summary,omitzero"`
	Payload   *string `json:"payload,omitzero"`
	DedupeKey *string `json:"dedupe_key,omitzero"`
}

type actionWire struct {
	Kind        *string     `json:"kind,omitzero"`
	Target      *string     `json:"target,omitzero"`
	Envelope    *string     `json:"envelope,omitzero"`
	MessageID   *string     `json:"message_id,omitzero"`
	Mode        *string     `json:"delivery_mode,omitzero"`
	Holder      *holderWire `json:"holder,omitzero"`
	IDForm      *string     `json:"forward_id_form,omitzero"`
	NonceSuffix *string     `json:"nonce_suffix,omitzero"`
}

type controlWire struct {
	ID           *string       `json:"id,omitzero"`
	State        *string       `json:"state,omitzero"`
	Command      *string       `json:"command,omitzero"`
	Digest       *string       `json:"command_digest,omitzero"`
	Owner        *callerWire   `json:"owner,omitzero"`
	Scope        *[]string     `json:"scope,omitzero"`
	Role         *string       `json:"role,omitzero"`
	AttemptID    *string       `json:"attempt_id,omitzero"`
	DispatchedAt *string       `json:"dispatched_at,omitzero"`
	StartedBy    *executorWire `json:"started_by,omitzero"`
	StartedAt    *string       `json:"started_at,omitzero"`
	Result       *string       `json:"result,omitzero"`
	ClosedBy     *string       `json:"closed_by,omitzero"`
}

// EncodeAdmissionRecord encodes the admission record stored at key. It refuses a record that its
// strict decoder would refuse.
func EncodeAdmissionRecord(key string, record AdmissionRecord) ([]byte, error) {
	var wire admissionWire
	if record.Send != nil {
		wire.Send = sendToWire(*record.Send)
	}
	if record.Control != nil {
		wire.Control = controlToWire(*record.Control)
	}
	data, err := encodeCanonical(wire)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeAdmissionRecord(key, data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeAdmissionRecord strictly decodes the admission record stored at key: exactly one of the
// SEND and CONTROL arms, every required member present, every value in range, and a record whose
// own fields give key's id-hash: a SEND record's verified sending caller and publication id, an
// imported record's publication id alone, and a CONTROL record's id.
func DecodeAdmissionRecord(key string, data []byte) (AdmissionRecord, error) {
	info, err := keyOf(KindAdmission, key)
	if err != nil {
		return AdmissionRecord{}, err
	}
	var wire admissionWire
	if err := decodeStrict(KindAdmission, key, data, &wire); err != nil {
		return AdmissionRecord{}, err
	}
	c := recordCheck{kind: KindAdmission, key: key}
	var record AdmissionRecord
	switch {
	case wire.Send == nil && wire.Control == nil:
		c.fail("the record holds neither the SEND nor the CONTROL arm")
	case wire.Send != nil && wire.Control != nil:
		c.fail("the record holds both the SEND and the CONTROL arm, and one id binds one kind")
	case wire.Send != nil:
		send := sendFromWire(&c, *wire.Send)
		checkSend(&c, send)
		record.Send = &send
	default:
		control := controlFromWire(&c, *wire.Control)
		checkControl(&c, control)
		record.Control = &control
	}
	if c.err == nil {
		if own := admissionIDHash(record); own != info.IDHash {
			c.fail("the record's own fields give the id-hash %s, not the key's", own)
		}
	}
	if c.err != nil {
		return AdmissionRecord{}, c.err
	}
	return record, nil
}

func admissionIDHash(r AdmissionRecord) string {
	switch {
	case r.Control != nil:
		return ControlKeyHash(r.Control.ID)
	case r.Send.Caller != nil:
		return SendKeyHash(*r.Send.Caller, r.Send.PublicationID)
	}
	return ImportedKeyHash(r.Send.PublicationID)
}

const (
	callerKeyTag   = "envoy-role-caller-key-v1"
	importedKeyTag = "envoy-role-imported-key-v1"
	controlKeyTag  = "envoy-role-control-key-v1"
)

// SendKeyHash is the id-hash of the key adm.<generation>.<id-hash> of the SEND record that caller
// sends under publicationID: the lowercase hex SHA-256 that the native digest writer's convention
// gives for rolelease's caller-key tag, then the length-prefixed caller kind, identity and session,
// the session empty unless the caller is a session caller, then the message-id publication id's
// kind byte and its length-prefixed text. The key holds no process, no listener and no stated
// sender, so a client restart or another listener keeps it, and two sessions of one identity have
// two keys.
func SendKeyHash(caller SendingCaller, publicationID string) string {
	session := ""
	if caller.Kind == CallerSession {
		session = caller.Session
	}
	d := newKeyDigest(callerKeyTag)
	d.text(string(caller.Kind))
	d.text(caller.Identity)
	d.text(session)
	d.publication(native.MsgIDPublicationID(publicationID))
	return d.hexSum()
}

// ImportedKeyHash is the id-hash of the key of an imported record, which keeps no verified sending
// caller: the same writer under rolelease's id-alone tag, then the message-id publication id's kind
// byte and its length-prefixed text alone.
func ImportedKeyHash(publicationID string) string {
	return importedKeyHash(native.MsgIDPublicationID(publicationID))
}

func importedKeyHash(id native.PublicationID) string {
	d := newKeyDigest(importedKeyTag)
	d.publication(id)
	return d.hexSum()
}

// ControlKeyHash is the id-hash of the key of the CONTROL record of id: the same writer under
// rolelease's CONTROL tag, then the id's kind byte and its length-prefixed text. A caller-visible
// CONTROL operation's key ctl.<generation>.<role>.<id> names this id-hash.
func ControlKeyHash(id string) string {
	return controlKeyHash(native.MsgIDPublicationID(id))
}

func controlKeyHash(id native.PublicationID) string {
	d := newKeyDigest(controlKeyTag)
	d.publication(id)
	return d.hexSum()
}

type keyDigest struct {
	hash hash.Hash
}

func newKeyDigest(tag string) keyDigest {
	d := keyDigest{hash: sha256.New()}
	d.text(tag)
	return d
}

func (d keyDigest) text(s string) {
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(s)))
	d.hash.Write(length[:])
	io.WriteString(d.hash, s)
}

func (d keyDigest) publication(id native.PublicationID) {
	d.hash.Write([]byte{byte(id.Kind)})
	d.text(id.Text)
}

func (d keyDigest) hexSum() string {
	var sum [sha256.Size]byte
	return hex.EncodeToString(d.hash.Sum(sum[:0]))
}

func isOriginSubject(subject string) bool {
	if subject == "" || len(subject) > native.SubjectMaxBytes {
		return false
	}
	for token := range strings.SplitSeq(subject, ".") {
		if !native.ValidSubjectToken(token) {
			return false
		}
	}
	return true
}

func sendToWire(r SendRecord) *sendWire {
	wire := &sendWire{
		State:         new(string(r.State)),
		PublicationID: new(r.PublicationID),
		OriginSubject: new(r.OriginSubject),
		StatedSender:  new(r.StatedSender),
		Sender:        &senderWire{Kind: new(string(r.SenderKind)), Route: new(string(r.Route))},
		Caller:        callerToWire(r.Caller),
		Role:          new(r.Role),
		Project:       new(r.Project),
		Path:          new(string(r.Path)),
		Action:        actionToWire(r.Action),
		Copy:          copyToWire(r.Copy),
		Retired:       copyToWire(r.Retired),
		Answer:        answerToWire(r.Answer),
		CreatedAt:     new(formatFixedTime(r.CreatedAt)),
		Source:        noticeSourceToWire(r.Source),
		Original:      copyToWire(r.Original),
		Decision:      decisionToWire(r.Decision),
	}
	if r.MarkerOnly {
		wire.MarkerOnly = new(true)
	}
	if r.Converted || positiveAction(r) {
		wire.Converted = new(r.Converted)
	}
	if !r.AnsweredAt.IsZero() {
		wire.AnsweredAt = new(formatFixedTime(r.AnsweredAt))
	}
	if r.Message != "" {
		wire.Message = new(r.Message)
	}
	if r.Notice != nil {
		wire.Notice = &noticeWire{Topic: new(r.Notice.Topic), Summary: new(r.Notice.Summary), Payload: new(r.Notice.Payload), DedupeKey: new(r.Notice.DedupeKey)}
	}
	if r.WakePending {
		wire.WakePending = new(true)
	}
	if r.WakeID != "" {
		wire.WakeID = new(r.WakeID)
	}
	if r.ReadUnknown {
		wire.ReadState = new(readStateUnknown)
	}
	if r.Anchor != nil {
		wire.Anchor = copyToWire(&StoredCopy{StreamID: r.Anchor.StreamID, Sequence: r.Anchor.Sequence, StoredAt: r.Anchor.StoredAt})
	}
	return wire
}

const readStateUnknown = "unknown"

func sendFromWire(c *recordCheck, w sendWire) SendRecord {
	r := SendRecord{
		State:         SendState(c.text("state", w.State)),
		PublicationID: c.text("publication_id", w.PublicationID),
		OriginSubject: c.text("origin_subject", w.OriginSubject),
		Role:          c.text("role", w.Role),
		Project:       c.text("project", w.Project),
		Path:          AdmissionPath(c.text("path", w.Path)),
		CreatedAt:     c.time("created_at", w.CreatedAt),
	}
	if c.err == nil && !isOriginSubject(r.OriginSubject) {
		c.fail("member \"origin_subject\" is no subject of at most %d bytes of valid tokens", native.SubjectMaxBytes)
	}
	if c.present("stated_sender", w.StatedSender != nil) {
		r.StatedSender = *w.StatedSender
		if !isPlainText(r.StatedSender) {
			c.fail("member \"stated_sender\" holds a control character")
		}
	}
	if c.present("sender", w.Sender != nil) {
		r.SenderKind = CallerKind(c.text("sender.kind", w.Sender.Kind))
		r.Route = SenderRoute(c.text("sender.route", w.Sender.Route))
	}
	r.Caller = callerFromWire(c, "caller", w.Caller)
	if w.Action != nil {
		r.Action = actionFromWire(c, *w.Action)
	}
	if w.Message != nil {
		r.Message = *w.Message
		if r.Message == "" {
			c.fail("member \"message\" is empty")
		}
	}
	if w.Copy != nil {
		r.Copy = copyFromWire(c, "copy", *w.Copy, keepOptional)
	}
	if w.Answer != nil {
		r.Answer = answerFromWire(c, "answer", *w.Answer)
	}
	if w.AnsweredAt != nil {
		r.AnsweredAt = c.time("answered_at", w.AnsweredAt)
	}
	if w.Notice != nil {
		r.Notice = &DaemonNotice{
			Topic:     c.text("daemon_notice.topic", w.Notice.Topic),
			DedupeKey: c.text("daemon_notice.dedupe_key", w.Notice.DedupeKey),
		}
		if c.present("daemon_notice.summary", w.Notice.Summary != nil) && c.present("daemon_notice.payload", w.Notice.Payload != nil) {
			r.Notice.Summary, r.Notice.Payload = *w.Notice.Summary, *w.Notice.Payload
		}
	}
	r.WakePending = c.flag("wake_pending", w.WakePending)
	if w.WakeID != nil {
		r.WakeID = c.hex("wake_id", w.WakeID, 32)
	}
	if w.ReadState != nil {
		if *w.ReadState != readStateUnknown {
			c.fail("member \"read_state\" is %q, not %q", *w.ReadState, readStateUnknown)
		}
		r.ReadUnknown = true
	}
	if w.Anchor != nil {
		anchor := copyFromWire(c, "import_anchor", *w.Anchor, keepAbsent)
		r.Anchor = &ImportAnchor{StreamID: anchor.StreamID, Sequence: anchor.Sequence, StoredAt: anchor.StoredAt}
	}
	if w.Retired != nil {
		r.Retired = copyFromWire(c, "retired_to", *w.Retired, keepAbsent)
	}
	r.Source, r.Decision = noticeSourceFromWire(c, w.Source), decisionFromWire(c, w.Decision)
	if w.Original != nil {
		r.Original = copyFromWire(c, "original", *w.Original, keepOptional)
	}
	if w.MarkerOnly != nil {
		if r.MarkerOnly = *w.MarkerOnly; !r.MarkerOnly {
			c.fail("member \"marker_only\" is false; a record whose copy is its own omits it")
		}
	}
	r.Converted = positiveAction(r)
	if w.Converted != nil {
		if !*w.Converted && !r.Converted {
			c.fail("member \"converted\" is false on a record that is no legacy action with a positive answer")
		}
		r.Converted = *w.Converted
	}
	return r
}

func positiveAction(r SendRecord) bool {
	return r.Path == PathAction && r.Answer != nil && r.Answer.Outcome != OutcomeRefused
}

func checkSend(c *recordCheck, r SendRecord) {
	if c.err != nil {
		return
	}
	if !slices.Contains([]SendState{SendAccepting, SendStored, SendSettled, SendUncertain, SendRefused, SendEnded}, r.State) {
		c.fail("member \"state\" is %q, no SEND state", r.State)
	}
	if !isRecordText(r.PublicationID) {
		c.fail("member \"publication_id\" is no publication id")
	}
	if !slices.Contains([]CallerKind{CallerSession, CallerDispatch, CallerDaemon, CallerOperator}, r.SenderKind) {
		c.fail("member \"sender.kind\" is %q, no caller kind", r.SenderKind)
	}
	if r.Route != RouteDirect && r.Route != RouteListener {
		c.fail("member \"sender.route\" is %q, no route", r.Route)
	}
	if (r.Caller == nil) == (r.Anchor == nil) {
		c.fail("a record keeps a verified sending caller exactly when it carries no imported anchor")
	}
	if r.Caller != nil && r.Caller.Kind != r.SenderKind {
		c.fail("the verified sending caller is of kind %q, and the sender of kind %q", r.Caller.Kind, r.SenderKind)
	}
	if !isRoleKeyToken(r.Role) {
		c.fail("member \"role\" is %q, no role key", r.Role)
	}
	if !isProjectToken(r.Project) {
		c.fail("member \"project\" is %q, no project", r.Project)
	}
	switch r.Path {
	case PathCanonical:
		if r.Action != nil {
			c.fail("a canonical record holds a legacy action")
		}
	case PathAction:
		if r.Action == nil {
			c.fail("member \"action\" is missing from a record of the listener-action path")
		}
	default:
		c.fail("member \"path\" is %q, no admission path", r.Path)
	}
	checkSendState(c, r)
	checkRetained(c, r)
	if r.Notice != nil && r.SenderKind != CallerDaemon {
		c.fail("member \"daemon_notice\" is set on a send of kind %q", r.SenderKind)
	}
	if !r.AnsweredAt.IsZero() && (r.State == SendAccepting || r.State == SendUncertain) {
		c.fail("member \"answered_at\" is set on an open record")
	}
	if r.Notice == nil && r.SenderKind == CallerDaemon && r.State != SendRefused {
		c.fail("member \"daemon_notice\" is missing from a daemon send")
	}
	if r.WakePending != (r.WakeID != "") {
		c.fail("the wake-pending mark and the wake id are set only together")
	}
	if r.WakePending && r.State != SendStored && r.State != SendSettled && r.State != SendEnded {
		c.fail("a wake is pending on a record in state %q", r.State)
	}
	if r.Retired != nil && (r.Path != PathAction || (r.State != SendStored && r.State != SendSettled)) {
		c.fail("member \"retired_to\" is set on a %s record of the %s path, not on a stored or settled legacy action", r.State, r.Path)
	}
	if r.Converted && (r.Path != PathAction || r.Answer == nil || r.State == SendUncertain || r.State == SendRefused) {
		c.fail("member \"converted\" is set on a %s record of the %s path, not on a legacy action that a move gave a positive answer", r.State, r.Path)
	}
	if r.Copy != nil && !r.Copy.KeepUntil.IsZero() && r.Path != PathAction {
		c.fail("member \"copy.keep_until\" is set on a record of the %s path, and only a legacy action's settlement names a keep deadline", r.Path)
	}
}

func checkSendState(c *recordCheck, r SendRecord) {
	switch r.State {
	case SendAccepting:
		if r.Copy != nil {
			c.fail("an accepting record holds a copy")
		}
		if r.Path == PathCanonical && r.Message == "" {
			c.fail("a canonical accepting record holds its message")
		}
		if r.Path == PathAction && (r.Message != "" || (r.Answer != nil) != r.Converted) {
			c.fail("an accepting legacy action holds its message in its action, and a selected answer exactly once a move converted it")
		}
		checkPositive(c, r)
	case SendStored, SendSettled:
		if r.Copy == nil || r.Message != "" {
			c.fail("a %s record holds its copy instead of its message", r.State)
		}
		checkPositive(c, r)
	case SendUncertain:
		if r.Path != PathAction || r.Copy != nil || r.Message != "" || r.Answer != nil {
			c.fail("an uncertain record is a legacy action with no copy and no answer")
		}
	case SendRefused, SendEnded:
		if r.Copy != nil || r.Message != "" {
			c.fail("a %s record holds no copy and no message", r.State)
		}
		switch {
		case r.Answer == nil || r.Answer.Outcome != OutcomeRefused:
			c.fail("a %s record holds a refused answer", r.State)
		case (r.State == SendEnded) != (r.Answer.Reason == ReasonLost):
			c.fail("the old-record end, and only it, is refused with the reason lost")
		}
	}
}

func checkPositive(c *recordCheck, r SendRecord) {
	if r.Answer != nil && r.Answer.Outcome == OutcomeRefused {
		c.fail("a %s record holds a refused answer", r.State)
	}
}

func controlToWire(r ControlRecord) *controlWire {
	scope := slices.Clone(r.Scope)
	if scope == nil {
		scope = []string{}
	}
	wire := &controlWire{
		ID:        new(r.ID),
		State:     new(string(r.State)),
		Command:   new(r.Command),
		Digest:    new(r.Digest),
		Owner:     callerToWire(&r.Owner),
		Scope:     &scope,
		Role:      new(r.Role),
		AttemptID: new(r.AttemptID),
		StartedBy: executorToWire(r.StartedBy),
	}
	if !r.DispatchedAt.IsZero() {
		wire.DispatchedAt = new(formatFixedTime(r.DispatchedAt))
	}
	if !r.StartedAt.IsZero() {
		wire.StartedAt = new(formatFixedTime(r.StartedAt))
	}
	if r.Result != "" {
		wire.Result = new(r.Result)
	}
	if r.ClosedBy != "" {
		wire.ClosedBy = new(r.ClosedBy)
	}
	return wire
}

func controlFromWire(c *recordCheck, w controlWire) ControlRecord {
	r := ControlRecord{
		ID:        c.text("id", w.ID),
		State:     ControlState(c.text("state", w.State)),
		Command:   c.text("command", w.Command),
		Digest:    c.hex("command_digest", w.Digest, 64),
		Role:      c.text("role", w.Role),
		AttemptID: c.text("attempt_id", w.AttemptID),
	}
	if owner := callerFromWire(c, "owner", w.Owner); c.present("owner", owner != nil) {
		r.Owner = *owner
	}
	if c.present("scope", w.Scope != nil) {
		r.Scope = *w.Scope
	}
	if w.DispatchedAt != nil {
		r.DispatchedAt = c.time("dispatched_at", w.DispatchedAt)
	}
	r.StartedBy = executorFromWire(c, "started_by", w.StartedBy)
	if w.StartedAt != nil {
		r.StartedAt = c.time("started_at", w.StartedAt)
	}
	if w.Result != nil {
		r.Result = c.text("result", w.Result)
	}
	if w.ClosedBy != nil {
		r.ClosedBy = c.hex("closed_by", w.ClosedBy, 32)
	}
	return r
}

func checkControl(c *recordCheck, r ControlRecord) {
	if c.err != nil {
		return
	}
	if !isRoleKeyToken(r.Role) {
		c.fail("member \"role\" is %q, no role key", r.Role)
	}
	for i, project := range r.Scope {
		if !isProjectToken(project) || (i > 0 && r.Scope[i-1] >= project) {
			c.fail("member \"scope\" is not an ascending list of distinct projects")
			break
		}
	}
	dispatched, started := !r.DispatchedAt.IsZero(), !r.StartedAt.IsZero()
	if started != (r.StartedBy != nil) {
		c.fail("the executor-start claim names the executor that won it and its time together, and a record with no won start claim names no executor")
	}
	if started && !dispatched {
		c.fail("an executor-start claim follows the dispatch claim")
	}
	result, closed := r.Result != "", r.ClosedBy != ""
	var fits bool
	switch r.State {
	case ControlAdmitted:
		fits = !dispatched && !started && !result && !closed
	case ControlDispatched:
		fits = dispatched && !started && !result && !closed
	case ControlStarted:
		fits = started && !result && !closed
	case ControlDone:
		fits = started && result
	case ControlEffectUnknown:
		fits = started && !result
	case ControlNeverExecuted:
		fits = !started && !result && closed
	default:
		c.fail("member \"state\" is %q, no CONTROL state", r.State)
		return
	}
	if !fits {
		c.fail("a CONTROL record in state %q holds a dispatch claim %t, an executor-start claim %t, a real result %t and a move's close %t", r.State, dispatched, started, result, closed)
	}
}

func callerToWire(caller *SendingCaller) *callerWire {
	if caller == nil {
		return nil
	}
	wire := &callerWire{Kind: new(string(caller.Kind)), Identity: new(caller.Identity)}
	if caller.Session != "" {
		wire.Session = new(caller.Session)
	}
	return wire
}

func callerFromWire(c *recordCheck, member string, w *callerWire) *SendingCaller {
	if w == nil {
		return nil
	}
	caller := &SendingCaller{
		Kind:     CallerKind(c.text(member+".kind", w.Kind)),
		Identity: c.text(member+".identity", w.Identity),
	}
	if w.Session != nil {
		caller.Session = *w.Session
		if !native.ValidNativeSessionID(caller.Session) {
			c.fail("member %q is no session id", member+".session")
		}
	}
	if !slices.Contains([]CallerKind{CallerSession, CallerDispatch, CallerDaemon, CallerOperator}, caller.Kind) {
		c.fail("member %q is %q, no caller kind", member+".kind", caller.Kind)
	}
	if caller.Kind == CallerSession && caller.Session == "" {
		c.fail("member %q is missing from a session caller", member+".session")
	}
	return caller
}

func executorToWire(executor *ExecutorIdentity) *executorWire {
	if executor == nil {
		return nil
	}
	wire := &executorWire{Kind: new(string(executor.Kind)), Identity: new(executor.Identity), Process: new(executor.Process)}
	if executor.Session != "" {
		wire.Session = new(executor.Session)
	}
	return wire
}

func executorFromWire(c *recordCheck, member string, w *executorWire) *ExecutorIdentity {
	if w == nil {
		return nil
	}
	executor := &ExecutorIdentity{
		Kind:     CallerKind(c.text(member+".kind", w.Kind)),
		Identity: c.text(member+".identity", w.Identity),
	}
	if c.present(member+".process", w.Process != nil) {
		executor.Process = *w.Process
	}
	if w.Session != nil {
		executor.Session = *w.Session
		if !native.ValidNativeSessionID(executor.Session) {
			c.fail("member %q is no session id", member+".session")
		}
	}
	switch {
	case !slices.Contains([]CallerKind{CallerSession, CallerDispatch, CallerDaemon, CallerOperator, CallerListener}, executor.Kind):
		c.fail("member %q is %q, no caller kind", member+".kind", executor.Kind)
	case executor.Kind == CallerSession && executor.Session == "":
		c.fail("member %q is missing from a session executor", member+".session")
	case executor.Kind == CallerListener && w.Session != nil:
		c.fail("member %q is present on a listener executor", member+".session")
	case executor.Process == "" || !isClientInstanceID(executor.Process):
		c.fail("member %q is no executor instance id", member+".process")
	}
	return executor
}

func holderToWire(holder *HolderSnapshot) *holderWire {
	if holder == nil {
		return nil
	}
	wire := &holderWire{Session: new(holder.Session), Process: new(holder.Process), State: new(string(holder.State))}
	if holder.Pair != (Pair{}) {
		wire.Generation, wire.Epoch = new(holder.Pair.Generation), new(holder.Pair.Count)
	}
	return wire
}

func holderFromWire(c *recordCheck, member string, w *holderWire) *HolderSnapshot {
	if w == nil {
		return nil
	}
	holder := &HolderSnapshot{
		Session: c.text(member+".session", w.Session),
		State:   HolderState(c.text(member+".holder_state", w.State)),
	}
	if c.present(member+".process", w.Process != nil) {
		holder.Process = *w.Process
	}
	if w.Generation != nil || w.Epoch != nil {
		holder.Pair = Pair{Generation: c.counter(member+".holder_generation", w.Generation, 1), Count: c.counter(member+".holder_epoch", w.Epoch, 0)}
	}
	if !native.ValidNativeSessionID(holder.Session) {
		c.fail("member %q is no session id", member+".session")
	}
	if !isClientInstanceID(holder.Process) {
		c.fail("member %q is no client instance id", member+".process")
	}
	if !slices.Contains([]HolderState{HolderLive, HolderUnresponsive, HolderGone, HolderStopped}, holder.State) {
		c.fail("member %q is %q, no holder state", member+".holder_state", holder.State)
	}
	return holder
}

func answerToWire(answer *SelectedAnswer) *answerWire {
	if answer == nil {
		return nil
	}
	wire := &answerWire{Outcome: new(string(answer.Outcome)), Holder: holderToWire(answer.Holder)}
	if answer.Reason != "" {
		wire.Reason = new(string(answer.Reason))
	}
	return wire
}

func answerFromWire(c *recordCheck, member string, w answerWire) *SelectedAnswer {
	answer := &SelectedAnswer{
		Outcome: Outcome(c.text(member+".outcome", w.Outcome)),
		Holder:  holderFromWire(c, member+".holder", w.Holder),
	}
	if w.Reason != nil {
		answer.Reason = RefusalReason(c.text(member+".reason", w.Reason))
	}
	checkAnswer(c, member, *answer)
	return answer
}

func checkAnswer(c *recordCheck, member string, answer SelectedAnswer) {
	switch answer.Outcome {
	case OutcomeDelivered:
		if answer.Reason != "" || answer.Holder == nil {
			c.fail("member %q is delivered, which names its holder and no reason", member)
		}
	case OutcomeStored:
		if answer.Reason != "" || answer.Holder != nil {
			c.fail("member %q is stored, which names no reason and no holder", member)
		}
	case OutcomeRefused:
		switch {
		case !slices.Contains(refusalReasons, answer.Reason):
			c.fail("member %q is refused with %q, no refusal reason", member, answer.Reason)
		case answer.Reason == ReasonHolderLapsed && answer.Holder == nil:
			c.fail("member %q is refused with %q, which names the holder", member, answer.Reason)
		case !reasonNamesHolder(answer.Reason) && answer.Holder != nil:
			c.fail("member %q is refused with %q, which names no holder", member, answer.Reason)
		}
	default:
		c.fail("member %q has outcome %q, which no record holds", member, answer.Outcome)
	}
}

func copyToWire(copy *StoredCopy) *copyWire {
	if copy == nil {
		return nil
	}
	wire := &copyWire{StreamID: new(copy.StreamID), Sequence: new(copy.Sequence), StoredAt: new(formatFixedTime(copy.StoredAt))}
	if !copy.KeepUntil.IsZero() {
		wire.KeepUntil = new(formatFixedTime(copy.KeepUntil))
	}
	return wire
}

func copyFromWire(c *recordCheck, member string, w copyWire, keep keepRule) *StoredCopy {
	copy := &StoredCopy{
		StreamID: c.stream(member+".stream_id", w.StreamID),
		Sequence: c.counter(member+".sequence", w.Sequence, 1),
		StoredAt: c.time(member+".stored_at", w.StoredAt),
	}
	switch {
	case w.KeepUntil != nil && keep == keepAbsent:
		c.fail("member %q is set on a copy that names no keep deadline", member+".keep_until")
	case w.KeepUntil != nil || keep == keepRequired:
		copy.KeepUntil = c.time(member+".keep_until", w.KeepUntil)
	}
	return copy
}

func actionToWire(action *LegacyAction) *actionWire {
	if action == nil {
		return nil
	}
	wire := &actionWire{
		Kind:      new(string(action.Kind)),
		Target:    new(action.Target),
		Envelope:  new(action.Envelope),
		MessageID: new(action.MessageID),
		Mode:      new(string(action.Mode)),
		Holder:    holderToWire(action.Holder),
	}
	if action.IDForm != "" {
		wire.IDForm = new(string(action.IDForm))
	}
	if action.NonceSuffix != "" {
		wire.NonceSuffix = new(action.NonceSuffix)
	}
	return wire
}

func actionFromWire(c *recordCheck, w actionWire) *LegacyAction {
	action := &LegacyAction{
		Kind:      ActionKind(c.text("action.kind", w.Kind)),
		Target:    c.text("action.target", w.Target),
		Envelope:  c.text("action.envelope", w.Envelope),
		MessageID: c.text("action.message_id", w.MessageID),
		Mode:      SendMode(c.text("action.delivery_mode", w.Mode)),
		Holder:    holderFromWire(c, "action.holder", w.Holder),
	}
	if c.err == nil && action.Mode != ModeOrdinary && action.Mode != ModeConnectedOnly {
		c.fail("member \"action.delivery_mode\" is %q, no delivery mode", action.Mode)
	}
	if w.IDForm != nil {
		action.IDForm = ForwardIDForm(c.text("action.forward_id_form", w.IDForm))
	}
	if w.NonceSuffix != nil {
		action.NonceSuffix = c.hex("action.nonce_suffix", w.NonceSuffix, 32)
	}
	switch action.Kind {
	case ActionKeep:
		if action.IDForm != "" {
			c.fail("a keep records no forward id form")
		}
	case ActionForward:
		prefixed := strings.HasPrefix(action.MessageID, prefixedForwardIDPrefix)
		switch {
		case action.Holder == nil:
			c.fail("a forward names the holder it observed")
		case action.IDForm == ForwardIDPrefixed && !(prefixed && isLowerHex(action.MessageID[len(prefixedForwardIDPrefix):], 64)):
			c.fail("a prefixed forward's message id is not role-forward:<forward digest>")
		case action.IDForm == ForwardIDLegacy && prefixed:
			c.fail("a legacy-form forward's message id is prefixed")
		case action.IDForm != ForwardIDPrefixed && action.IDForm != ForwardIDLegacy:
			c.fail("member \"action.forward_id_form\" is %q, no forward id form", action.IDForm)
		}
	default:
		c.fail("member \"action.kind\" is %q, no legacy action kind", action.Kind)
	}
	return action
}

// MoveDecision is the decision that a move records, with its import and bound to its activation
// id, for one open legacy action: exactly one of a stored settlement on its named copy, a refusal,
// case 4's canonical send decision with the delivery mode that the action recorded, whose first
// application selects the answer on the new lease, the old-record end, or a CONTROL close. A SEND's
// decision names its action by Digest, the action's publication digest. DuplicateAt is when the
// move's scan verified another writer's copy of a forward's id, on a stored settlement alone.
type MoveDecision struct {
	ActivationID string
	Digest       string
	DuplicateAt  time.Time
	Stored       *StoredCopy
	Refused      *SelectedAnswer
	Canonical    SendMode
	Lost         bool
	Close        ControlState
}

type moveDecisionWire struct {
	ActivationID *string     `json:"activation_id,omitzero"`
	Digest       *string     `json:"digest,omitzero"`
	DuplicateAt  *string     `json:"duplicate_at,omitzero"`
	Stored       *copyWire   `json:"stored,omitzero"`
	Refused      *answerWire `json:"refused,omitzero"`
	Canonical    *string     `json:"canonical,omitzero"`
	Lost         *bool       `json:"lost,omitzero"`
	Close        *string     `json:"close,omitzero"`
}

// EncodeMoveDecision encodes a move's decision. It refuses a decision that its strict decoder
// would refuse for the decision's own activation id.
func EncodeMoveDecision(decision MoveDecision) ([]byte, error) {
	wire := moveDecisionWire{ActivationID: new(decision.ActivationID), Digest: setText(decision.Digest), Stored: copyToWire(decision.Stored), Refused: answerToWire(decision.Refused)}
	if !decision.DuplicateAt.IsZero() {
		wire.DuplicateAt = new(formatFixedTime(decision.DuplicateAt))
	}
	if decision.Canonical != "" {
		wire.Canonical = new(string(decision.Canonical))
	}
	if decision.Lost {
		wire.Lost = new(true)
	}
	if decision.Close != "" {
		wire.Close = new(string(decision.Close))
	}
	data, err := encodeCanonical(wire)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeMoveDecision(decision.ActivationID, data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeMoveDecision strictly decodes a move's decision and refuses one that is not bound to
// activationID, the activation id of the move that applies it.
func DecodeMoveDecision(activationID string, data []byte) (MoveDecision, error) {
	var wire moveDecisionWire
	if err := decodeStrict(KindAdmission, "", data, &wire); err != nil {
		return MoveDecision{}, err
	}
	c := recordCheck{kind: KindAdmission}
	decision := MoveDecision{ActivationID: c.hex("activation_id", wire.ActivationID, 32)}
	if c.err == nil && decision.ActivationID != activationID {
		c.fail("the decision is bound to activation %q, not to this move's %q", decision.ActivationID, activationID)
	}
	outcomes := 0
	if wire.Stored != nil {
		outcomes++
		decision.Stored = copyFromWire(&c, "stored", *wire.Stored, keepOptional)
	}
	if wire.Refused != nil {
		outcomes++
		decision.Refused = answerFromWire(&c, "refused", *wire.Refused)
		if c.err == nil && !slices.Contains(bindingRefusals, decision.Refused.Reason) {
			c.fail("member \"refused\" is refused with %q, which no binding holds", decision.Refused.Reason)
		}
	}
	if wire.Canonical != nil {
		outcomes++
		decision.Canonical = SendMode(c.text("canonical", wire.Canonical))
		if decision.Canonical != ModeOrdinary && decision.Canonical != ModeConnectedOnly {
			c.fail("member \"canonical\" is %q, no delivery mode", decision.Canonical)
		}
	}
	if wire.Lost != nil {
		outcomes++
		decision.Lost = c.flag("lost", wire.Lost)
	}
	if wire.Close != nil {
		outcomes++
		decision.Close = ControlState(c.text("close", wire.Close))
		if decision.Close != ControlNeverExecuted && decision.Close != ControlEffectUnknown {
			c.fail("member \"close\" is %q, no move's close of a CONTROL", decision.Close)
		}
	}
	if outcomes != 1 {
		c.fail("the decision holds %d outcomes, not exactly one", outcomes)
	}
	if wire.Close == nil {
		decision.Digest = c.hex("digest", wire.Digest, 64)
	} else if wire.Digest != nil {
		c.fail("member \"digest\" is set on a CONTROL close")
	}
	if wire.DuplicateAt != nil {
		decision.DuplicateAt = c.time("duplicate_at", wire.DuplicateAt)
		if decision.Stored == nil {
			c.fail("member \"duplicate_at\" is set on a decision that settles on no copy")
		}
	}
	if c.err != nil {
		return MoveDecision{}, c.err
	}
	return decision, nil
}

// UnavailableReason is the reason of an unavailable role send answer.
type UnavailableReason string

// The only reasons an unavailable answer carries. The two that name a full store are given only
// while legacyRoleRoute is false.
const (
	UnavailableRateLimited    UnavailableReason = "sender_rate_limited"
	UnavailableMoveFailed     UnavailableReason = "role_move_failed"
	UnavailableLeaseStoreFull UnavailableReason = "lease_store_full"
	UnavailableMailboxFull    UnavailableReason = "mailbox_full"
)

// SendCondition is what the role service reached for one send, the input of
// DecideRoleSendAnswer.
type SendCondition string

// The conditions of a send. ConditionMailboxFull and ConditionLeaseStoreFull are an accepted send's
// write that waits at a full ENVOY_MAILBOXES or envoy_role_leases; ConditionPending is a write that
// waits at a subject the stream does not capture, or a same-id retry over an open record;
// ConditionUnavailable is any other unavailable answer, with the wait its caller gives.
const (
	ConditionDelivered      SendCondition = "delivered"
	ConditionStored         SendCondition = "stored"
	ConditionRefused        SendCondition = "refused"
	ConditionRateLimited    SendCondition = "rate_limited"
	ConditionMoveFailed     SendCondition = "move_failed"
	ConditionMailboxFull    SendCondition = "mailbox_full"
	ConditionLeaseStoreFull SendCondition = "lease_store_full"
	ConditionPending        SendCondition = "pending"
	ConditionUnavailable    SendCondition = "unavailable"
)

// PendingRetryAfterMS is the retry_after_ms of an unavailable answer whose accepted send waits for a
// write, and of a same-id retry over an open record.
const PendingRetryAfterMS = 1000

// SendSituation is the input of DecideRoleSendAnswer: the condition, the refusal reason and the
// holder it names, the wait in milliseconds for a rate limit, a failed move or another unavailable
// answer, and the setting legacyRoleRoute.
type SendSituation struct {
	Condition       SendCondition
	Reason          RefusalReason
	Holder          *HolderSnapshot
	WaitMS          uint64
	LegacyRoleRoute bool
}

// RoleSendAnswer is the role send's answer that DecideRoleSendAnswer selects. The role service's wire
// type carries it; Reason is a RefusalReason with refused and an UnavailableReason, or empty, with
// unavailable, and RetryAfterMS is set only with unavailable.
type RoleSendAnswer struct {
	Outcome      Outcome
	Reason       string
	RetryAfterMS uint64
	Holder       *HolderSnapshot
}

// ErrInvalidSendSituation marks a SendSituation that DecideRoleSendAnswer cannot answer.
var ErrInvalidSendSituation = errors.New("rolelease: invalid send situation")

// DecideRoleSendAnswer selects the role send's answer for the situation s. It sets a reason with
// refused, and with unavailable only one of the four UnavailableReasons, the two that name a full
// store only while legacyRoleRoute is false; it sets retry_after_ms only with unavailable.
func DecideRoleSendAnswer(s SendSituation) (RoleSendAnswer, error) {
	invalid := func(format string, args ...any) (RoleSendAnswer, error) {
		return RoleSendAnswer{}, fmt.Errorf("%w: %s", ErrInvalidSendSituation, fmt.Sprintf(format, args...))
	}
	usesWait := s.Condition == ConditionRateLimited || s.Condition == ConditionMoveFailed || s.Condition == ConditionUnavailable
	if usesWait && s.WaitMS == 0 {
		return invalid("condition %q needs a wait", s.Condition)
	}
	if !usesWait && s.WaitMS != 0 {
		return invalid("condition %q takes no wait", s.Condition)
	}
	if s.Condition != ConditionRefused && s.Reason != "" {
		return invalid("condition %q takes no refusal reason", s.Condition)
	}
	if s.Condition != ConditionDelivered && s.Condition != ConditionRefused && s.Holder != nil {
		return invalid("condition %q names no holder", s.Condition)
	}
	switch s.Condition {
	case ConditionDelivered, ConditionStored, ConditionRefused:
		answer := SelectedAnswer{Outcome: Outcome(s.Condition), Reason: s.Reason, Holder: s.Holder}
		c := recordCheck{kind: KindAdmission}
		checkAnswer(&c, "answer", answer)
		if s.Holder != nil {
			holderFromWire(&c, "answer.holder", holderToWire(s.Holder))
		}
		if c.err != nil {
			return invalid("%v", c.err)
		}
		return RoleSendAnswer{Outcome: answer.Outcome, Reason: string(answer.Reason), Holder: answer.Holder}, nil
	case ConditionRateLimited:
		return unavailableAnswer(UnavailableRateLimited, s.WaitMS), nil
	case ConditionMoveFailed:
		return unavailableAnswer(UnavailableMoveFailed, s.WaitMS), nil
	case ConditionMailboxFull, ConditionLeaseStoreFull:
		if s.LegacyRoleRoute {
			return unavailableAnswer("", PendingRetryAfterMS), nil
		}
		return unavailableAnswer(UnavailableReason(s.Condition), PendingRetryAfterMS), nil
	case ConditionPending:
		return unavailableAnswer("", PendingRetryAfterMS), nil
	case ConditionUnavailable:
		return unavailableAnswer("", s.WaitMS), nil
	}
	return invalid("%q is no send condition", s.Condition)
}

func unavailableAnswer(reason UnavailableReason, retryAfterMS uint64) RoleSendAnswer {
	return RoleSendAnswer{Outcome: OutcomeUnavailable, Reason: string(reason), RetryAfterMS: retryAfterMS}
}
