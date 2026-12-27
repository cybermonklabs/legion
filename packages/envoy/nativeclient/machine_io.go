package nativeclient

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The Inputs a Machine takes and the Effects it returns. Each Input names its context and carries
// Now, the moment it happened on the driver's clock; the machine reads Now only to place the timers
// it arms. Each Effect is one thing the driver does, in the order the machine returns them.

// Input is one event of a context, or of the whole session. Only this package's types are Inputs.
type Input interface {
	// contextID is the context the input is of, "" for an input of the whole session, and when
	// its Now.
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
	// RestoredThrough is the restored_through of a successful tail answer: the restored stream's
	// last sequence while its writers were held, so a copy at or below it is one the restore kept.
	// nil says no recorded restore kept a copy of the stream; a pointer to 0 is a boundary of 0.
	RestoredThrough *uint64
}

// CatchupAnswer is the answer to a SendCatchup request, which comes after the read's last frame.
type CatchupAnswer struct {
	Now     time.Time
	Context string
	Answer  listenerwire.CatchupCatchupAnswer
}

// InheritedAnswer is the answer to a SendInherited request, which comes after the read's last
// frame.
type InheritedAnswer struct {
	Now     time.Time
	Context string
	Answer  listenerwire.CatchupInheritedAnswer
}

// RegistrationAnswer is the answer to a SendRegistration request: its result, which names the
// registration in force's change id in place of the request's where the registration equals the
// one in force and committed nothing; its challenge, the state the host reports before the context
// registers again; or its refusal.
type RegistrationAnswer struct {
	Now       time.Time
	Context   string
	RequestID string
	Result    *listenerwire.CatchupRegisterResult
	Challenge *native.ContextChallenge
	Refusal   *native.ContextRefusal
	Err       error
}

// ContextIsNewAnswer is the host's answer to the AskContextIsNew effect of ticket Ticket: whether
// the context is new, or Err for a question that failed or got no answer, which the machine asks
// again after Periods.Retry and takes as neither answer.
type ContextIsNewAnswer struct {
	Now     time.Time
	Context string
	Ticket  uint64
	New     bool
	Err     error
}

// RequestFailed is a request the driver could not send, or that ended with no answer on the
// driver's side (no responders, a closed connection): the request of verb Verb whose id is
// RequestID, a role read's (SendRoleCatchup) under the verb catchup.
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

// PositionFound answers the WritePosition effect Write of a context that started with no record:
// the write met one, and Position is that record as its key holds it at the stream's leader. The
// machine takes it as the context's confirmed start in place of its own: it keeps the record's
// pair unless a registration in force names another, which it then writes over it; it keeps the
// restore bound it holds of the record's identity; and for a record of another mailbox identity it
// sends a tail check. A record of another mailbox, or of no mailbox stream, is taken as
// PositionWriteFailed.
type PositionFound struct {
	Now      time.Time
	Context  string
	Write    uint64
	Position native.NativePosition
}

// ContextResumed answers the ResumeContext effect: Position is the record that the context's key
// holds, as the driver confirmed it at the stream's leader after the earlier run of the same
// context id stopped writing, or nil for a key that holds none. The driver then confirms the
// context's live subscription with Subscribed.
type ContextResumed struct {
	Now      time.Time
	Context  string
	Position *native.NativePosition
}

// SavedSourceTold answers the TellSavedSource effect of its ticket, once the host's call returned.
type SavedSourceTold struct {
	Now     time.Time
	Context string
	Ticket  uint64
}

// RoleCatchupAnswer is the answer to a SendRoleCatchup request, which comes after the read's last
// frame, as native.DecodeRoleCatchupAnswer took it against the request it names.
type RoleCatchupAnswer struct {
	Now     time.Time
	Context string
	Answer  native.RoleCatchupAnswer
}

// RoleHeld is a role lease the context holds, as a granted claim's answer names it. Of a mailbox
// the context holds at that pair it raises the committed position and expiry floor and sends no
// read. Another pair starts a new epoch, which inherits no receipt of the old one, and each of its
// mailboxes, like a mailbox the context did not hold, is read from the handled position the claim
// names, page by page to its tail. A project it does not name is a role mailbox
// the context no longer holds. A mailbox that a scope change's old context still holds is taken at
// once and read once that context hands it over.
type RoleHeld struct {
	Now     time.Time
	Context string
	Role    HeldRole
}

// ReceiptAnswer is the role service's answer to the SendReceipt effect Attempt, as
// native.DecodeRoleReceiptAnswer took it, with the request it answers.
type ReceiptAnswer struct {
	Now     time.Time
	Context string
	Attempt uint64
	Request native.RoleReceiptRequest
	Answer  native.RoleReceiptAnswer
}

// LeaseAnswer is the answer to the ReadLease effect Attempt, as native.DecodeRoleLeaseRead took
// it.
type LeaseAnswer struct {
	Now     time.Time
	Context string
	Attempt uint64
	Read    native.RoleLeaseRead
}

// DeadLetterAnswer is the answer to a SendDeadLetter request.
type DeadLetterAnswer struct {
	Now     time.Time
	Context string
	Answer  listenerwire.CatchupDeadLetterAnswer
}

// RetirementAnswer is the answer to a SendRetirement request.
type RetirementAnswer struct {
	Now       time.Time
	Context   string
	RequestID string
	Result    *native.ContextCommitAnswer
	Refusal   *native.ContextRefusal
	Err       error
}

// ChangeTopics is a follow (Verb listenerwire.CatchupVerbFollow) or an unfollow
// (listenerwire.CatchupVerbUnfollow) of Topics by the context. The context takes its changes one at a
// time in the order they came; the follows the host holds take a change only once catch-up commits
// it, and every later registration of the context sends them. A TopicsChanged naming Ticket ends it.
// HandleTicket is the Ticket of the Deliver whose Handle makes this unfollow, 0 for none: while that
// Handle runs, the report a refused unfollow's recovery owes may run beside it.
type ChangeTopics struct {
	Now          time.Time
	Context      string
	Ticket       uint64
	Verb         listenerwire.CatchupVerb
	Topics       []string
	HandleTicket uint64
}

// FollowAnswer is the answer to a SendFollow request.
type FollowAnswer struct {
	Now       time.Time
	Context   string
	RequestID string
	Result    *native.ContextCommitAnswer
	Refusal   *native.ContextRefusal
	Err       error
}

// UnfollowAnswer is the answer to a SendUnfollow request.
type UnfollowAnswer struct {
	Now       time.Time
	Context   string
	RequestID string
	Result    *native.ContextCommitAnswer
	Refusal   *native.ContextRefusal
	Err       error
}

// ContextPartStored renews the answer wait of attempt RequestID of a registration, follow or
// unfollow while its change goes on: the service stored one of its part requests, or refused it
// text_missing or authority_missing, after which its requests go again from the first. RequestID
// is the machine's attempt, which no part answer names.
type ContextPartStored struct {
	Now       time.Time
	Context   string
	RequestID string
	Verb      listenerwire.CatchupVerb
}

// ChangeScope moves the session from its context From to the new context To, in the order of a
// scope change: To registers; From's handler stops, and From's owed work ends; To reads its merged
// view until read_seq reaches its activation point; From retires on its own connection, and a Close
// of that connection follows the retirement's final answer. To reads without waiting for From's
// retirement, so a failed one blocks nothing, and From retires only once the last context the
// session moved to is registered, so no mail reaches neither.
//
// The change waits for each open host call of From and of every context before it, whose answer
// counts there alone, and for each loss their host has not saved, except one that To reports again.
// It waits for their owed position writes, dead letters and role receipts for two
// Periods.Heartbeat at most, and for none of them once the connection they went on has ended. A
// message whose last answer is wait or error, or that ends so during the change, stays unhandled
// and goes to To where To's access and topics admit it. Each role mailbox is handed over by itself.
//
// The driver supplies To's confirmed surviving Position when its key exists, including a return to
// an earlier scope. A context with no key starts at zero. To names no role; its driver confirms its
// live subscription with Subscribed. To may name a context that the machine still holds as leaving:
// the machine then takes no Position, ends the earlier run first and asks the driver to start the
// new one with ResumeContext.
type ChangeScope struct {
	Now  time.Time
	From string
	To   ContextConfig
}

// EndSession ends the session itself, which the host calls when the session ends and never at a
// suspension. The machine stops every context's registration, its registration again after a
// retired or unknown tail answer and its recovery on reconnect, gives the host nothing more and
// sends no other request; it sends the retirement of every context at once, each on its own
// connection as soon as that connection is up, and asks again after an unavailable answer. Once
// every retirement has its final answer, every Handle, ReportGap and ContextIsNew call already made
// has returned and every position write already permitted is durable, it reports every answer
// (EndReport) and closes the session's connection (Close). A context whose retirement fails stays
// registered.
type EndSession struct {
	Now time.Time
}

// Suspend stops the machine for a session that returns later under the same id: it retires no
// context, so each stays registered and its mail waits in its mailbox. As at EndSession, the machine
// starts no other work; once every Handle, ReportGap and ContextIsNew call already made has returned
// and every position write already permitted is durable, it closes the session's connection (Close)
// and takes no input after it. The end waits for no other method of the host.
type Suspend struct {
	Now time.Time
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
func (in InheritedAnswer) contextID() string     { return in.Context }
func (in RegistrationAnswer) contextID() string  { return in.Context }
func (in RequestFailed) contextID() string       { return in.Context }
func (in HostAnswer) contextID() string          { return in.Context }
func (in PositionWritten) contextID() string     { return in.Context }
func (in PositionWriteFailed) contextID() string { return in.Context }
func (in PositionFound) contextID() string       { return in.Context }
func (in ContextResumed) contextID() string      { return in.Context }
func (in SavedSourceTold) contextID() string     { return in.Context }
func (in RoleHeld) contextID() string            { return in.Context }
func (in RoleCatchupAnswer) contextID() string   { return in.Context }
func (in ReceiptAnswer) contextID() string       { return in.Context }
func (in LeaseAnswer) contextID() string         { return in.Context }
func (in DeadLetterAnswer) contextID() string    { return in.Context }
func (in RetirementAnswer) contextID() string    { return in.Context }
func (in ChangeTopics) contextID() string        { return in.Context }
func (in FollowAnswer) contextID() string        { return in.Context }
func (in UnfollowAnswer) contextID() string      { return in.Context }
func (in ContextPartStored) contextID() string   { return in.Context }
func (in ContextIsNewAnswer) contextID() string  { return in.Context }
func (in ChangeScope) contextID() string         { return in.From }
func (in EndSession) contextID() string          { return "" }
func (in Suspend) contextID() string             { return "" }
func (in TimerFired) contextID() string          { return in.Timer.Context }

func (in Subscribed) when() time.Time          { return in.Now }
func (in Disconnected) when() time.Time        { return in.Now }
func (in LiveMessage) when() time.Time         { return in.Now }
func (in TailAnswer) when() time.Time          { return in.Now }
func (in CatchupAnswer) when() time.Time       { return in.Now }
func (in InheritedAnswer) when() time.Time     { return in.Now }
func (in RegistrationAnswer) when() time.Time  { return in.Now }
func (in RequestFailed) when() time.Time       { return in.Now }
func (in HostAnswer) when() time.Time          { return in.Now }
func (in PositionWritten) when() time.Time     { return in.Now }
func (in PositionWriteFailed) when() time.Time { return in.Now }
func (in PositionFound) when() time.Time       { return in.Now }
func (in ContextResumed) when() time.Time      { return in.Now }
func (in SavedSourceTold) when() time.Time     { return in.Now }
func (in RoleHeld) when() time.Time            { return in.Now }
func (in RoleCatchupAnswer) when() time.Time   { return in.Now }
func (in ReceiptAnswer) when() time.Time       { return in.Now }
func (in LeaseAnswer) when() time.Time         { return in.Now }
func (in DeadLetterAnswer) when() time.Time    { return in.Now }
func (in RetirementAnswer) when() time.Time    { return in.Now }
func (in ChangeTopics) when() time.Time        { return in.Now }
func (in FollowAnswer) when() time.Time        { return in.Now }
func (in UnfollowAnswer) when() time.Time      { return in.Now }
func (in ContextPartStored) when() time.Time   { return in.Now }
func (in ContextIsNewAnswer) when() time.Time  { return in.Now }
func (in ChangeScope) when() time.Time         { return in.Now }
func (in EndSession) when() time.Time          { return in.Now }
func (in Suspend) when() time.Time             { return in.Now }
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
	// HostUnopened: the host ends the wait for a copy the agent never opened; only Handle takes it.
	HostUnopened HostOutcome = native.UnopenedReason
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

// SendInherited sends an inherited read of the predecessors' mail,
// envoy.catchup.v1.inherited.session.<sid>.<ctx>: its request id, the progress made since the last
// report an answer took, and the predecessor it goes on from. Its frames come on the context's live
// subject, and its answer as InheritedAnswer.
type SendInherited struct {
	Context string
	Request listenerwire.CatchupInheritedRequest
}

// SendRoleCatchup sends one page of an ordered read of one held role mailbox on the role service's
// request subject, envoy.roles.v1.catchup.session.<sid>.<ctx> (native.RoleCatchupSubject): its
// request id, the mailbox's project and role, the position its stored order is passed to, and the
// page's bounds (RoleBuffer.PageFrames and PageBytes). Its frames come on the context's live
// subject, and its answer as RoleCatchupAnswer.
type SendRoleCatchup struct {
	Context string
	Request native.RoleCatchupRequest
}

// SendReceipt sends one role receipt, envoy.roles.v1.receipt.session.<sid>.<ctx>: a handled copy's,
// or the refusal receipt of a copy the context refused permanently, whose Request carries the
// refusal. The driver answers with ReceiptAnswer naming Attempt; each send of a receipt, a resend
// of the same one too, is an attempt of its own.
type SendReceipt struct {
	Context string
	Attempt uint64
	Request native.RoleReceiptRequest
}

// ReadLease reads the lease of the role a role mailbox is of, envoy.roles.v1.read.session.<sid>.<ctx>,
// with Request, that mailbox's role and project, as its body. The driver answers with LeaseAnswer
// naming Attempt.
type ReadLease struct {
	Context string
	Attempt uint64
	Request native.RoleLeaseReadRequest
}

// SendRegistration sends the context's registration, envoy.catchup.v1.register.session.<sid>.<ctx>.
// Every attempt of one registration carries the registration's change id under a request id of its
// own, so the service answers a retry as it answered the registration, and stores it once.
type SendRegistration struct {
	Context string
	Request listenerwire.CatchupRegisterRequest
}

// SendDeadLetter sends a permanent refusal to the catch-up service's dead-letter intake,
// envoy.catchup.v1.deadletter.session.<sid>.<ctx>. Its request names the copy by its frame's
// mailbox stream identity, sequence and stored time, and each attempt has a request id of its own.
// Only a durable result, copy_not_found or bad_request permits completion.
type SendDeadLetter struct {
	Context string
	Request listenerwire.CatchupDeadLetterRequest
}

// DeadLetterRefused reports a dead-letter refusal for ERROR logging.
// Retrying marks the first unexpected known nonfinal answer for this stored copy in this
// context run. Otherwise Code is copy_not_found or bad_request and the copy is excluded.
// The remaining fields identify the copy and its permanent refusal.
type DeadLetterRefused struct {
	Context           string
	MailboxSubject    string
	MailboxSeq        uint64
	MailboxStreamID   string
	PublicationDigest string
	Reason, Detail    string
	Code              listenerwire.CatchupRefusalCode
	Retrying          bool
}

// SendRetirement sends the context's retirement, envoy.catchup.v1.retire.session.<sid>.<ctx>, on
// the context's own connection; every attempt carries the retirement's change id under a request
// id of its own.
type SendRetirement struct {
	Context string
	Request listenerwire.CatchupRetireRequest
}

// SendFollow sends a follow of the context, envoy.catchup.v1.follow.session.<sid>.<ctx>, and
// SendUnfollow an unfollow, envoy.catchup.v1.unfollow.session.<sid>.<ctx>: every attempt carries the
// change's change id under a request id of its own.
type SendFollow struct {
	Context string
	Request listenerwire.CatchupFollowRequest
}

type SendUnfollow struct {
	Context string
	Request listenerwire.CatchupUnfollowRequest
}

// TopicsChanged ends the ChangeTopics of Ticket: Commit is catch-up's commit answer, which the
// follows the host holds have taken, or Err says why it ended without one: a final refusal
// (*TopicsRefused), the session's end (ErrEnding), a scope change that stops the context
// (ErrContextLeaving), or a change the machine cannot take. Both are nil only for a change from the
// open Handle of a context whose next run waits for it (ResumeContext): that run's registration, or
// a change after it, carries it.
type TopicsChanged struct {
	Context string
	Ticket  uint64
	Commit  *native.ContextCommitAnswer
	Err     error
}

// DropChange ends attempt RequestID of a registration, follow, unfollow or retirement (Verb) that
// the machine stopped waiting for while its answer could still come: the change ended, or the
// attempt lost its answer and no next attempt could take its place. The driver sends none of the
// part requests or the manifest it has still to send, and takes no answer to it.
type DropChange struct {
	Context   string
	Verb      listenerwire.CatchupVerb
	RequestID string
}

// EndReport is what the session end reports once every context's retirement has its final
// answer: every answer the service gave, an unavailable one and its retry's answer included, in
// the order they came. A Close of the session's connection follows it.
type EndReport struct {
	Retirements []RetirementReport
}

// RetirementReport is one answer to a retirement: the context, when the attempt it answers was
// sent and when its answer came, on the driver's clock, and the answer.
type RetirementReport struct {
	Context    string
	SentAt     time.Time
	AnsweredAt time.Time
	Result     *native.ContextCommitAnswer
	Refusal    *native.ContextRefusal
	Err        error
}

// Close closes a connection: with Context "", the session's, at its end after the EndReport or at
// a suspension; after a scope change, the old context Context's, once its retirement has its final
// answer. The machine holds no state of a closed context and takes no input after the session's
// Close.
type Close struct {
	Context string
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

// AskContextIsNew asks the host whether the context is new, over a challenge's missing head:
// GenerationSeen is the challenge's generation_seen as it carried it, nil where it carried none.
// The host answers with ContextIsNewAnswer naming Ticket.
type AskContextIsNew struct {
	Context        string
	Ticket         uint64
	GenerationSeen *time.Time
}

// WithheldCopies tells the host how many copies one catch-up request withheld in place of a copy
// the context's token no longer sees: one effect for each request whose frames held at least one
// withheld item, with that request's count. It takes no answer and releases no later work.
type WithheldCopies struct {
	Context string
	Count   uint64
}

// WaitsForNewerReader tells the host that a copy cannot be read by this library. It takes no
// HostAnswer and releases no later work.
type WaitsForNewerReader struct {
	Context string
	Copy    NewerFormatCopy
}

func (WaitsForNewerReader) effect() {}
func (AskContextIsNew) effect()     {}
func (WithheldCopies) effect()      {}

// WritePosition writes the context's position to envoy_session_positions, under the key subject
// native.NativePositionKeySubject builds for its session and context, n.<pkey>, which the driver
// reads off its mailbox subject. The driver answers with PositionWritten or PositionWriteFailed
// naming Write.
type WritePosition struct {
	Context  string
	Write    uint64
	Position native.NativePosition
}

// TellSavedSource tells the host the source place in the position that context Context starts from,
// or that there was none (Source nil), once for each start of the context and for each return to
// it. The machine gives the host no copy of the context until SavedSourceTold names Ticket.
type TellSavedSource struct {
	Context string
	Ticket  uint64
	Source  *SourcePlace
}

func (TellSavedSource) effect() {}

// ScopeChanged says whether the machine took the ChangeScope to context Context: Err is nil where
// it did, and why not where it changed nothing.
type ScopeChanged struct {
	Context string
	Err     error
}

func (ScopeChanged) effect() {}

// StopPositionWrites ends the wait for the context's position write in flight, which a scope change
// no longer waits for. The driver makes no further attempt of it and answers it no more. An attempt
// that already went can still be stored.
type StopPositionWrites struct {
	Context string
}

// ResumeContext starts the fresh run of a context the session returned to, after the earlier run of
// the same context id ended its session work and its sent retirement. The driver keeps the context's
// connection and its role requests in flight, ends every other request in flight on it, takes no
// late answer of the earlier run's position writes, reads the position again and answers with
// ContextResumed.
type ResumeContext struct {
	Context string
}

func (StopPositionWrites) effect() {}
func (ResumeContext) effect()      {}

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

func (SendTail) effect()          {}
func (SendCatchup) effect()       {}
func (SendInherited) effect()     {}
func (SendRoleCatchup) effect()   {}
func (SendRegistration) effect()  {}
func (SendDeadLetter) effect()    {}
func (DeadLetterRefused) effect() {}
func (SendRetirement) effect()    {}
func (SendFollow) effect()        {}
func (SendUnfollow) effect()      {}
func (TopicsChanged) effect()     {}
func (DropChange) effect()        {}
func (SendReceipt) effect()       {}
func (ReadLease) effect()         {}
func (Deliver) effect()           {}
func (ReportGap) effect()         {}
func (WritePosition) effect()     {}
func (EndReport) effect()         {}
func (Close) effect()             {}
func (Arm) effect()               {}
func (Disarm) effect()            {}
func (Count) effect()             {}

// The reasons of a Count.
const (
	// CountFrameRefused: native.DecodeFrame refused the message; Detail is the FrameError's reason.
	// An operator replay's frame whose replay header names no operator identity counts too, with
	// Detail native.RefusalInvalidHeader. A frame whose Envoy-Mailbox-Predecessor value
	// native.ParseMailboxPredecessor refuses counts too, with Detail native.RefusalInvalidHeader,
	// and a withheld item that carries a body, with Detail native.RefusalForbiddenBody.
	CountFrameRefused = "frame_refused"
	// CountWrongMailbox: the frame names a mailbox the context may not read.
	CountWrongMailbox = "wrong_mailbox"
	// CountEnvelopeRefused: a copy's body is no envelope. A permanent refusal, whose dead letter, or
	// a role copy's refusal receipt, names this reason and its decoder's error; a replay's copy is
	// dropped. Detail is the error.
	CountEnvelopeRefused = "envelope_refused"
	// CountNewerFormat: a stored copy waits for a newer reader. Detail is its format. Each stored
	// copy is counted once in a Machine's life, including across reconnects.
	CountNewerFormat = "newer_format"
	// CountAgentInputRefused: a copy of the daemon's agent-input family the host must not see
	// (native.ReadOrigin). A permanent refusal, whose dead letter, or a role copy's refusal receipt,
	// names this reason and its case; a replay's copy is dropped. Detail is the case, one of the
	// native.AgentInputRefusal* words.
	CountAgentInputRefused = native.AgentInputRefused
	// CountForgedSource: a copy whose envelope's source native.PublisherSourceAllowed refuses on
	// its Envoy-Origin-Subject. A permanent refusal, whose dead letter, or a role copy's refusal
	// receipt, names this reason and the source; a replay's copy is dropped. Detail is the source.
	CountForgedSource = native.ForgedSourceReason
	// CountWrongIdentity: a tail answer named another mailbox_stream_id than the frame's.
	CountWrongIdentity = "wrong_identity"
	// CountChainBreak: a catch-up frame whose Nats-Last-Sequence is not its request's chain head.
	CountChainBreak = "chain_break"
	// CountStaleFrame: a catch-up frame of no pending attempt; or a buffered role frame dropped where a
	// new hold or a handover's deadline starts its mailbox's read again, Detail "handover".
	CountStaleFrame = "stale_frame"
	// CountStaleAnswer: an answer that names no pending request, or one already answered; Detail
	// names what it answers (a catch-up verb, "host", "position", "receipt" or "lease").
	CountStaleAnswer = "stale_answer"
	// CountBufferOverflow: a frame discarded by a full live buffer. Of a role mailbox, Detail
	// "reserve" is a live frame that found the reserve full while the mailbox read in order, and
	// "page" a frame that took a page past the bounds its request sent.
	CountBufferOverflow = "buffer_overflow"
	// CountDisconnected: a buffered frame discarded with the connection. A copy the context had
	// accepted is kept until its view brings it again or passes its place, and counts nothing.
	CountDisconnected = "disconnected"
	// CountDuplicate: a frame at or behind the context's position; it raises repeats. A role copy
	// at or behind where its mailbox's stored order is passed counts too, and raises nothing.
	CountDuplicate = "duplicate"
	// CountNotInView: a frame of another mailbox after the context's activation point, which its
	// view no longer reads.
	CountNotInView = "not_in_view"
	// CountRefusal: a service refusal the machine does not retry at its interval, Detail its code;
	// an answer with neither result nor refusal, Detail "no result"; or a role read's gap whose
	// digest native.GapDigest refused, Detail its error.
	CountRefusal = "refusal"
	// CountDeadLetterRefused counts each terminal or unexpected known nonfinal dead-letter
	// answer. Detail is the refusal's code.
	CountDeadLetterRefused = "dead_letter_refused"
	// CountUnknownContext: an input naming a context the machine does not hold.
	CountUnknownContext = "unknown_context"
	// CountInvalidScopeChange: a ChangeScope the machine cannot take; Detail says why.
	CountInvalidScopeChange = "invalid_scope_change"
	// CountSessionEnded: an input after the session's Close, at its end or a suspension.
	CountSessionEnded = "session_ended"
	// CountReplayDropped: an operator replay's frame that carries no copy, which a replay shows the
	// host no more; Detail is its item type.
	CountReplayDropped = "replay_dropped"
	// CountWrongPair: a role frame naming another holder or epoch pair than the lease the context
	// holds, or one of a role whose held pair ended, Detail its Envoy-Frame-Request; or a buffered
	// role frame dropped when the held pair ends, a new epoch comes or a claim no longer names its
	// project, Detail "ended", "epoch" or "scope".
	CountWrongPair = "wrong_pair"
	// CountRoleEnded: a receipt refusal that ends the hold (native.ReceiptRefusalEndsHold:
	// other_holder or other_pair), or a lease read naming another holder or pair, ended the held
	// pair with its pending and queued receipts; Detail is the refusal's reason or what the lease
	// read named.
	CountRoleEnded = "role_ended"
	// CountInputClaimed: the role service refused a role receipt input_claimed. The receipt stays
	// pending and goes again after Periods.Retry, and its copy is not passed; a context a scope
	// change stops counts it as refused and sends it no more. Each such answer counts; Detail is
	// "<mailbox> <receipt_seq> age <age>", the age measured from the copy's stored time.
	CountInputClaimed = native.ReceiptRefusalInputClaimed
	// CountNotOwed: the role service refused a role receipt not_owed. The receipt goes no more and
	// the hold stays; a refused copy whose refusal receipt it was passes with no host call. A
	// refusal for a reason the library does not know goes the same way and counts under that
	// reason. Detail is "<mailbox> <receipt_seq>".
	CountNotOwed = native.ReceiptRefusalNotOwed
	// CountPredecessorMissing: an answered page of an ordered role read that let the mailbox go no
	// further, since the item next in line waits for a predecessor that neither the page nor its gap
	// evidence brought; the next page, from the same position, goes after Periods.Retry.
	CountPredecessorMissing = "predecessor_missing"
	// CountInvalidRole: a RoleHeld that names no role mailbox, a role mailbox another context holds
	// that no scope change stops, or a context that takes no hold: its registration was refused for
	// good, a scope change stops it, or the session is ending; Detail says which.
	CountInvalidRole = "invalid_role"
	// CountChangeIDFailed: NewChangeID drew no change id for a context change, a registration, a
	// follow, an unfollow or a retirement; the change draws again after Periods.Retry. Detail is the
	// error.
	CountChangeIDFailed = "change_id_failed"
)

// SourcePlace identifies one publication's place in its source stream.
type SourcePlace struct {
	StreamID string
	Seq      uint64
}

// Copy is one copy as the host handler receives it: its mailbox and sequence, its stored time,
// its publication digest, its source place, its verified origin, whether it is an operator's
// replay, and its decoded envelope.
type Copy struct {
	MailboxSubject string
	MailboxSeq     uint64
	// StoredAt is when the mailbox stream stored the copy, to the nanosecond in UTC.
	StoredAt          time.Time
	PublicationDigest string
	// Source is the source place of session mail, including predecessor mail, and nil for role mail.
	Source *SourcePlace
	// Origin is the verified origin native.ReadOrigin reads from the accepted frame alone: the
	// Envoy-Origin-Subject and Envoy-Origin-Project fan-out or the role service wrote, and for the
	// daemon's agent-input family alone the parsed token, session, kind and version. No body field,
	// stated sender or publisher's header goes into it.
	Origin native.Origin
	// Replay is the operator identity of a replay frame's listenerwire.CatchupReplayHeader, ""
	// for every other copy. A replay moves no position, and the host's answer for it writes nothing.
	Replay   string
	Envelope listenerwire.Envelope
}

// NewerFormatCopy identifies a copy whose envelope format this reader does not support.
type NewerFormatCopy struct {
	Session           string
	MailboxSubject    string
	MailboxSeq        uint64
	MailboxStreamID   string
	PublicationDigest string
	Origin            native.Origin
	Format            listenerwire.EnvelopeFormat
}

// The gap kinds the machine reports beside the mailbox gap kinds of native (GapKindRetention,
// GapKindStreamReplaced, GapKindRepositoryWithheld): the state a challenge binds, a retirement or a
// context with no registration it can resolve.
const (
	GapContextRetired = "context_retired"
	GapContextUnknown = "context_unknown"
)

// Gap is one gap the host is shown.
type Gap struct {
	// Kind is native.GapKindRetention, native.GapKindStreamReplaced,
	// native.GapKindRepositoryWithheld, GapContextRetired or GapContextUnknown, and for a role
	// mailbox's gap native.GapKindExpired, native.GapKindLost, native.GapKindRetention or
	// native.GapKindStreamReplaced.
	Kind string
	// Context and RecordKey are a challenge's report's and a context_unknown marker's: the context
	// the challenge binds or the marker names (Envoy-Gap-Context), and the record key the host keys
	// its record by, native.GapChallengeRecordKey of the binding as the machine decoded it or
	// native.GapLossRecordKey of the marker's Envoy-Gap-Loss. Both are empty for any other gap.
	Context   string
	RecordKey string
	// MailboxStreamID names a stored marker's actual stream; a generated stream_replaced gap
	// names the new stream. A context_unknown stored marker names only its context and loss.
	MailboxStreamID string
	// MailboxSubject and MailboxSeq name the gap marker a mailbox stores, or the predecessor's copy
	// that a retention gap comes before, and are empty for any other gap the machine learned from a
	// read and for a context_unknown marker's report, which names no position; a role mailbox's gap
	// names its mailbox always.
	MailboxSubject string
	MailboxSeq     uint64
	// FirstSeq is a read's retention gap's first sequence: the first copy it returned above the
	// watermark, or its tail plus one.
	FirstSeq uint64
	// RetirementSeq and RetirementStream are the pair of the retirement record a context_retired
	// gap is from, as the challenge's binding names it.
	RetirementSeq    uint64
	RetirementStream string
	// RoleGap is a role message's gap: its form, its covered current-history sequence or its
	// retention descriptor's interval, and its gap digest (native.GapDigest or
	// native.GapRangeDigest), which keys the receiver's durable gap record. It is nil for a
	// session mailbox's gap and for a role mailbox's stream_replaced gap.
	RoleGap *native.FrameGap
	// ReloadableIssueState names current Dispatch state the host can read again. It does not
	// recover the lost copies, identify their messages or events, or apply to role mail.
	ReloadableIssueState []IssueState
}

// IssueState is one issue (Project and Key), a project's issues (Project only), or the issues
// the context's scope permits (neither). Kind is "issue", "project" or "scope", respectively.
type IssueState struct {
	Kind    string
	Project string
	Key     string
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
	// TimerQuestion is the retry of a question over a missing head that failed or got no answer.
	TimerQuestion TimerKind = "question"
	// TimerWrite is the retry of a position write that failed.
	TimerWrite TimerKind = "write"
	// TimerRepeats is the write of a raised repeats count, one second after a duplicate.
	TimerRepeats TimerKind = "repeats"
	// TimerRoleRead is the deadline of a role read page's answer (Periods.CatchupAnswer), or the
	// wait before the mailbox's next page: the retry of a failed request, and Periods.Retry before
	// a page that asks again from where the last one started.
	TimerRoleRead TimerKind = "role_read"
	// TimerReceipt is the deadline of a role receipt's answer (Periods.RoleAnswer), or the wait a
	// retry answer's retry_after_ms asks for before the same receipt goes again.
	TimerReceipt TimerKind = "receipt"
	// TimerLease is the deadline of a lease read's answer (Periods.RoleAnswer).
	TimerLease TimerKind = "lease"
	// TimerDeadLetter is the deadline of a dead letter's answer (Periods.CatchupAnswer), or the
	// retry of a refused or failed one.
	TimerDeadLetter TimerKind = "dead_letter"
	// TimerRetirement is the deadline of a retirement's answer (Periods.CatchupAnswer), or the
	// retry of an unavailable or failed one.
	TimerRetirement TimerKind = "retirement"
	// TimerChange is the deadline or retry of a context's first pending follow or unfollow.
	TimerChange TimerKind = "change"
	// TimerInherited is the deadline of an inherited read's answer (Periods.CatchupAnswer), the retry
	// of a refused or failed one, or Periods.Retry before a page that moved no progress goes again.
	TimerInherited TimerKind = "inherited"
	// TimerHandover ends the wait of a scope change for a leaving context's owed position writes
	// and dead letters, or for the receipts one of its role mailboxes owes, two Periods.Heartbeat
	// after the change began. A role mailbox keeps it when its context starts again.
	TimerHandover TimerKind = "handover"
)

// Timer is one timer of one context, and of one of its role mailboxes when Mailbox names it.
type Timer struct {
	Kind    TimerKind
	Context string
	// Mailbox is the role mailbox subject of a role mailbox's timer (TimerHost, TimerRoleRead,
	// TimerReceipt, TimerLease and TimerHandover), "" for the context's own.
	Mailbox string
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
	// every value below is bound to. RegistrationStream, which the model does not hold, is the
	// registration in force's registration_stream beside its registration_seq.
	MailboxStreamID    string
	MailboxSeq         uint64
	ReadSeq            uint64
	RegistrationSeq    uint64
	RegistrationStream string
	SourceStreamID     string
	SourceSeq          uint64
	// AccountedSeq and AccountedAt are the retention watermark (the model's accAt), AccountedAt
	// zero while it is void.
	AccountedSeq uint64
	AccountedAt  time.Time
	Repeats      uint64
	// Registered is a registration in force the machine knows of.
	Registered bool
	// Activated is the position's activated: its read_seq passed the context's activation point. A
	// start's record shows it before a tail answer has named the record's identity and pair, while
	// the context takes no frame yet.
	Activated bool
	// Reading is a catch-up read in progress: wanted, or an attempt pending (the model's reading).
	Reading bool
	// GapDue is a read in progress whose retention gap is due before its first copy above the
	// watermark (the model's gapFlag).
	GapDue bool
	// Live holds the mailbox sequences of the republished frames the context buffers, in arrival
	// order (the model's live).
	Live []uint64
	// Topics are the applied follows, without any pending change.
	Topics []string
}
