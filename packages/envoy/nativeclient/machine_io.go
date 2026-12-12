package nativeclient

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The Inputs a Machine takes and the Effects it returns. Each Input names its context and carries
// Now, the moment it happened on the driver's clock; the machine reads Now only to place the timers
// it arms. Each Effect is one thing the driver does, in the order the machine returns them.

// Input is one event of a context. Only this package's types are Inputs.
type Input interface {
	// contextID is the context the input is of, and when its Now.
	contextID() string
	when() time.Time
}

// Subscribed is the confirmation, by a flush, of the context's live subscription: on first connect
// and on each reconnect. The machine holds no mailbox_stream_id until it has the answer of a tail
// request it sent after this.
type Subscribed struct {
	Now     time.Time
	Context string
}

// Disconnected is the loss of the context's connection. The buffered frames and the requests in
// progress go with it; the host's answer and the position write in flight do not.
type Disconnected struct {
	Now     time.Time
	Context string
}

// LiveMessage is one message on the context's live subject, as NATS delivered it: its header
// (a nats.Header) and its body. The machine decodes it itself and counts each message it drops.
type LiveMessage struct {
	Now     time.Time
	Context string
	Header  map[string][]string
	Data    []byte
}

// TailAnswer is the answer to a SendTail request.
type TailAnswer struct {
	Now     time.Time
	Context string
	Answer  listenerwire.CatchupTailAnswer
}

// CatchupAnswer is the answer to a SendCatchup request, which comes after the read's last frame.
type CatchupAnswer struct {
	Now     time.Time
	Context string
	Answer  listenerwire.CatchupCatchupAnswer
}

// RegistrationAnswer is the answer to a SendRegistration request.
type RegistrationAnswer struct {
	Now     time.Time
	Context string
	Answer  listenerwire.CatchupRegisterAnswer
}

// RequestFailed is a request the driver could not send, or that ended with no answer on the
// driver's side (no responders, a closed connection): the request of verb Verb whose id is
// RequestID.
type RequestFailed struct {
	Now       time.Time
	Context   string
	Verb      listenerwire.CatchupVerb
	RequestID string
}

// HostAnswer is the host's answer to the Deliver or ReportGap effect of ticket Ticket.
type HostAnswer struct {
	Now     time.Time
	Context string
	Ticket  uint64
	Outcome HostOutcome
}

// PositionWritten confirms that the WritePosition effect Write is durable in the bucket.
type PositionWritten struct {
	Now     time.Time
	Context string
	Write   uint64
}

// PositionWriteFailed reports that the WritePosition effect Write did not reach the bucket.
type PositionWriteFailed struct {
	Now     time.Time
	Context string
	Write   uint64
}

// TimerFired is a timer an Arm effect set, reaching its time. A timer the machine disarmed or
// armed again for a later time changes nothing when it fires.
type TimerFired struct {
	Now   time.Time
	Timer Timer
}

func (in Subscribed) contextID() string          { return in.Context }
func (in Disconnected) contextID() string        { return in.Context }
func (in LiveMessage) contextID() string         { return in.Context }
func (in TailAnswer) contextID() string          { return in.Context }
func (in CatchupAnswer) contextID() string       { return in.Context }
func (in RegistrationAnswer) contextID() string  { return in.Context }
func (in RequestFailed) contextID() string       { return in.Context }
func (in HostAnswer) contextID() string          { return in.Context }
func (in PositionWritten) contextID() string     { return in.Context }
func (in PositionWriteFailed) contextID() string { return in.Context }
func (in TimerFired) contextID() string          { return in.Timer.Context }

func (in Subscribed) when() time.Time          { return in.Now }
func (in Disconnected) when() time.Time        { return in.Now }
func (in LiveMessage) when() time.Time         { return in.Now }
func (in TailAnswer) when() time.Time          { return in.Now }
func (in CatchupAnswer) when() time.Time       { return in.Now }
func (in RegistrationAnswer) when() time.Time  { return in.Now }
func (in RequestFailed) when() time.Time       { return in.Now }
func (in HostAnswer) when() time.Time          { return in.Now }
func (in PositionWritten) when() time.Time     { return in.Now }
func (in PositionWriteFailed) when() time.Time { return in.Now }
func (in TimerFired) when() time.Time          { return in.Now }

// HostOutcome is the host handler's answer for one copy or gap.
type HostOutcome string

const (
	// HostApplied: the host's durable record now holds the message, or the gap it showed.
	HostApplied HostOutcome = "applied"
	// HostAlreadyApplied: the host's durable record already held it; the host showed nothing again.
	HostAlreadyApplied HostOutcome = "already_applied"
	// HostWait: the host cannot answer yet (its authority is unavailable); nothing advances.
	HostWait HostOutcome = "wait"
	// HostError: the host failed; nothing advances.
	HostError HostOutcome = "error"
)

// Effect is one thing the driver does for the machine. Only this package's types are Effects.
type Effect interface{ effect() }

// SendTail sends a tail check, envoy.catchup.v1.tail.session.<sid>.<ctx>.
type SendTail struct {
	Context string
	Request listenerwire.CatchupTailRequest
}

// SendCatchup sends a catch-up read, envoy.catchup.v1.catchup.session.<sid>.<ctx>: the merged view
// from read_seq before the context's activation point, its own mailbox from mailbox_seq after it.
type SendCatchup struct {
	Context string
	Request listenerwire.CatchupCatchupRequest
}

// SendRegistration sends the context's registration, envoy.catchup.v1.register.session.<sid>.<ctx>.
// A retry of the same registration keeps its request id, so the service answers it the same.
type SendRegistration struct {
	Context string
	Request listenerwire.CatchupRegisterRequest
}

// Deliver gives one copy to the host handler. The host answers with HostAnswer naming Ticket.
type Deliver struct {
	Context string
	Ticket  uint64
	Copy    Copy
}

// ReportGap shows one gap to the host, as a gap and never as a handled message. The host answers
// with HostAnswer naming Ticket once its record holds the gap.
type ReportGap struct {
	Context string
	Ticket  uint64
	Gap     Gap
}

// WritePosition writes the context's position to envoy_session_positions (key <sid>.<ctx>). The
// driver answers with PositionWritten or PositionWriteFailed naming Write.
type WritePosition struct {
	Context  string
	Write    uint64
	Position native.NativePosition
}

// Arm sets Timer to fire at At, replacing any earlier time it was set for.
type Arm struct {
	Timer Timer
	At    time.Time
}

// Disarm cancels Timer.
type Disarm struct {
	Timer Timer
}

// Count counts one thing the machine dropped, or one answer it did not take: Reason is one of the
// Count* words, and Detail says more where a reason has more to say (a FrameError's reason, a
// refusal's code).
type Count struct {
	Context string
	Reason  string
	Detail  string
}

func (SendTail) effect()         {}
func (SendCatchup) effect()      {}
func (SendRegistration) effect() {}
func (Deliver) effect()          {}
func (ReportGap) effect()        {}
func (WritePosition) effect()    {}
func (Arm) effect()              {}
func (Disarm) effect()           {}
func (Count) effect()            {}

// The reasons of a Count.
const (
	// CountFrameRefused: native.DecodeFrame refused the message; Detail is the FrameError's reason.
	CountFrameRefused = "frame_refused"
	// CountWrongMailbox: the frame names a mailbox the context may not read.
	CountWrongMailbox = "wrong_mailbox"
	// CountEnvelopeRefused: a copy's body is no envelope.
	CountEnvelopeRefused = "envelope_refused"
	// CountWrongIdentity: a tail answer named another mailbox_stream_id than the frame's.
	CountWrongIdentity = "wrong_identity"
	// CountChainBreak: a catch-up frame whose Nats-Last-Sequence is not its request's chain head.
	CountChainBreak = "chain_break"
	// CountStaleFrame: a catch-up frame of no pending attempt.
	CountStaleFrame = "stale_frame"
	// CountStaleAnswer: an answer that names no pending request, or one already answered; Detail
	// names what it answers (a catch-up verb, "host" or "position").
	CountStaleAnswer = "stale_answer"
	// CountBufferOverflow: a frame discarded by a full live buffer.
	CountBufferOverflow = "buffer_overflow"
	// CountDisconnected: a buffered frame discarded with the connection.
	CountDisconnected = "disconnected"
	// CountDuplicate: a frame at or behind the context's position; it raises repeats.
	CountDuplicate = "duplicate"
	// CountNotInView: a frame of another mailbox after the context's activation point, which its
	// view no longer reads.
	CountNotInView = "not_in_view"
	// CountRefusal: a service refusal the machine does not retry at its interval; Detail is its code.
	CountRefusal = "refusal"
	// CountUnknownContext: an input naming a context the machine does not hold.
	CountUnknownContext = "unknown_context"
)

// Copy is one copy as the host handler receives it: its mailbox and sequence, its publication
// digest, the origin subject and project fan-out wrote, and its decoded envelope.
type Copy struct {
	MailboxSubject    string
	MailboxSeq        uint64
	PublicationDigest string
	OriginSubject     string
	OriginProject     string
	Envelope          listenerwire.Envelope
}

// The gap kinds the machine reports beside the mailbox gap kinds of native (GapKindRetention,
// GapKindStreamReplaced, GapKindRepositoryWithheld): a context the tail check answers retired or
// unknown.
const (
	GapContextRetired = "context_retired"
	GapContextUnknown = "context_unknown"
)

// Gap is one gap the host is shown.
type Gap struct {
	// Kind is native.GapKindRetention, native.GapKindStreamReplaced,
	// native.GapKindRepositoryWithheld, GapContextRetired or GapContextUnknown.
	Kind string
	// MailboxStreamID is the mailbox stream identity the gap is under: for stream_replaced, the
	// new one.
	MailboxStreamID string
	// MailboxSubject and MailboxSeq name the gap marker a mailbox stores, and are empty for a gap
	// the machine learned from an answer.
	MailboxSubject string
	MailboxSeq     uint64
	// FirstSeq is a read's retention gap's first sequence: the first copy it returned above the
	// watermark, or its tail plus one.
	FirstSeq uint64
	// RetirementSeq is the sequence of the retirement record a context_retired gap is from.
	RetirementSeq uint64
}

// TimerKind names what a timer waits for.
type TimerKind string

const (
	// TimerHeartbeat is the context's next tail check (Periods.Heartbeat).
	TimerHeartbeat TimerKind = "heartbeat"
	// TimerTail is the deadline of a tail request's answer, or the retry of a refused one.
	TimerTail TimerKind = "tail"
	// TimerCatchup is the deadline of a catch-up attempt's answer (Periods.CatchupAnswer), or the
	// retry of a refused one.
	TimerCatchup TimerKind = "catchup"
	// TimerRegistration is the deadline of a registration's answer, or the retry of a refused one.
	TimerRegistration TimerKind = "registration"
	// TimerHost is the retry of a copy or gap the host answered wait or error for.
	TimerHost TimerKind = "host"
	// TimerWrite is the retry of a position write that failed.
	TimerWrite TimerKind = "write"
	// TimerRepeats is the write of a raised repeats count, one second after a duplicate.
	TimerRepeats TimerKind = "repeats"
)

// Timer is one timer of one context.
type Timer struct {
	Kind    TimerKind
	Context string
}

// ContextView is a copy of one context's state: the fields of the delivery-promise model's Client
// record, so the model's replay can compare them after each step, and the position the machine
// holds.
type ContextView struct {
	// Subscribed is a confirmed live subscription (the model's st "up" or "waiting"), and
	// HostWaiting a copy or gap the host answered wait or error for (st "waiting").
	Subscribed  bool
	HostWaiting bool
	// Held is the mailbox_stream_id the context holds from a tail answer, "" while it holds none.
	Held string
	// The position (the model's sid, mseq, rseq, reg and srcSeq): MailboxStreamID is the identity
	// every value below is bound to.
	MailboxStreamID string
	MailboxSeq      uint64
	ReadSeq         uint64
	RegistrationSeq uint64
	SourceStreamID  string
	SourceSeq       uint64
	// AccountedSeq and AccountedAt are the retention watermark (the model's accAt), AccountedAt
	// zero while it is void.
	AccountedSeq uint64
	AccountedAt  time.Time
	Repeats      uint64
	// Registered is a registration in force the machine knows of.
	Registered bool
	// Activated is read_seq at or past the context's activation point.
	Activated bool
	// Reading is a catch-up read in progress: wanted, or an attempt pending (the model's reading).
	Reading bool
	// GapDue is a read in progress whose retention gap is due before its first copy above the
	// watermark (the model's gapFlag).
	GapDue bool
	// Live holds the mailbox sequences of the republished frames the context buffers, in arrival
	// order (the model's live).
	Live []uint64
}
