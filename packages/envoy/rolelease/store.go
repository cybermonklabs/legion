package rolelease

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// The answers of the stores behind the boundaries of this file. A value that only the NATS
// adapters can see, such as the subject guard's unreadable answer, reaches the core as one of
// these.
var (
	ErrNotFound           = errors.New("rolelease: the store answered not found")
	ErrConditionFailed    = errors.New("rolelease: the write's condition did not hold")
	ErrStoreFull          = errors.New("rolelease: the store is full and refused the write")
	ErrAnswerLost         = errors.New("rolelease: the write got no answer, so whether it landed is unknown")
	ErrCopyStopped        = errors.New("rolelease: the send copy's stop time has come, so no copy is stored")
	ErrUnreadableSubject  = errors.New("rolelease: the stream lists the subject but cannot read its last message")
	ErrSubjectNotDeployed = errors.New("rolelease: no stream captures the subject")
	ErrNoObject           = errors.New("rolelease: the generation object does not exist")
	ErrObjectUnreadable   = errors.New("rolelease: the generation object's body is unreadable")
	ErrObjectConflict     = errors.New("rolelease: the generation object is not the copy the write read")
	ErrLowerGeneration    = errors.New("rolelease: the write would lower the generation")
	ErrObjectRefused      = errors.New("rolelease: the generation object refuses the body")
)

// CopyWindow is how long a send's copy can be stored after its admission record's creation.
const CopyWindow = 72 * time.Hour

// Entry is one version of a key: its value, or a delete or purge marker, and its revision, the
// stream sequence that stored it. UpTo is the stream sequence that the answer reflects, the
// Nats-UpTo-Sequence of a direct get.
type Entry struct {
	Key      string
	Value    []byte
	Revision uint64
	Deleted  bool
	UpTo     uint64
}

// Listing is one last-per-subject answer: the last version of every key that Filters match, or of
// every key where Filters is empty, delete markers included, and the stream's last sequence that the
// answer reflects. Tail is the stream's last sequence that its leader answered after this listing was
// asked for. A replica can answer from before Tail, and a listing can be as new as another read that
// is itself old, so only Tail shows that a key which the listing omits is absent. Every entry is as
// the bucket held it at LastSequence: a later version beside a key set from before it would show a
// state that the bucket never had.
type Listing struct {
	Entries      []Entry
	Filters      []string
	LastSequence uint64
	Tail         uint64
}

func (l Listing) whole(filters ...string) error {
	if l.LastSequence < l.Tail || l.Tail == 0 && (l.LastSequence != 0 || len(l.Filters) == 0) {
		return fmt.Errorf("%w: the listing ends at %d, and the leader's tail is %d", ErrReadBehind, l.LastSequence, l.Tail)
	}
	for _, e := range l.Entries {
		if e.Revision > l.LastSequence {
			return fmt.Errorf("%w: %s is at %d in a listing of the bucket at %d", ErrReadBehind, e.Key, e.Revision, l.LastSequence)
		}
	}
	for _, f := range filters {
		if len(l.Filters) > 0 && !slices.Contains(l.Filters, f) {
			return fmt.Errorf("%w: the listing was not asked for %s", ErrIncompleteEvidence, f)
		}
	}
	return nil
}

// RoleFilters are the filters of a listing that holds every key of role in generation: its lease, its
// index entries, its import groups, coverage and staged decisions, the records of its copies, and the
// admission records of the generation, whose keys name no role.
func RoleFilters(generation uint64, role string) []string {
	g := strconv.FormatUint(generation, 10)
	return []string{
		"lease." + g + "." + role, "adm." + g + ".*", "seq." + g + "." + role + ".>", "kimp." + g + "." + role + ".*", "kcov." + g + "." + role, "kdec." + g + "." + role + ".*",
		copyRecordFilter(generation, role),
	}
}

// CopyRecordFilter is the filter of a listing that holds the copy records of every role in generation,
// which the bound of a whole stack counts.
func CopyRecordFilter(generation uint64) string {
	return "copy." + strconv.FormatUint(generation, 10) + ".>"
}

func copyRecordFilter(generation uint64, role string) string {
	return "copy." + strconv.FormatUint(generation, 10) + "." + role + ".*"
}

// Bucket is a key-value bucket. Get answers a key's last version, a delete marker as an Entry with
// Deleted; it can answer from a stale replica, and can answer ErrNotFound once for a live key, so
// a decision conditions each write on the revision it read and never takes one ErrNotFound as
// absence. Absent is the leader-confirmed check of a reading of absence: true when the key holds
// no value, or ErrUnreadableSubject. List answers one last-per-subject listing with the stream
// sequence it reflects, which a decision accepts only at or above the sequence it needs. Apply
// executes one atomic batch: every operation lands, or none does.
type Bucket interface {
	Get(ctx context.Context, key string) (Entry, error)
	Absent(ctx context.Context, key string) (bool, error)
	List(ctx context.Context, filters ...string) (Listing, error)
	Apply(ctx context.Context, batch Batch) (Applied, error)
}

// Applied is a landed batch's answer: the revision that each operation stored, in order.
type Applied struct {
	Revisions []uint64
}

// MailboxCopy is one message as the stream leader stored it.
type MailboxCopy struct {
	StreamID      string
	Sequence      uint64
	StoredAt      time.Time
	Subject       string
	MsgID         string
	PublicationID string
	Digest        native.PublicationDigest
	Headers       native.Headers
	Body          []byte
}

// MailboxInfo is a stream's identity and its first and last sequences.
type MailboxInfo struct {
	StreamID      string
	FirstSequence uint64
	LastSequence  uint64
}

// Published is a publication's answer. A duplicate answer names the sequence that the stream
// says it stored before; it is evidence only after a leader read of that copy shows its subject
// and digest.
type Published struct {
	StreamID  string
	Sequence  uint64
	StoredAt  time.Time
	Duplicate bool
}

// Mailbox is a stream of copies: ENVOY_MAILBOXES, or ENVOY_NOTIFICATIONS for notices. Its stored
// times can fall as its sequences rise. Get answers the leader-stored copy at a sequence, or
// ErrNotFound; Copies answers the leader-stored copies of a subject above a sequence, at most
// limit of them.
type Mailbox interface {
	Info(ctx context.Context) (MailboxInfo, error)
	Get(ctx context.Context, sequence uint64) (MailboxCopy, error)
	Copies(ctx context.Context, subject string, after uint64, limit int) ([]MailboxCopy, error)
	Publish(ctx context.Context, publish Publish) (Published, error)
}

// PresenceRecord is one presence record with its canonical server-stored time. An empty
// ClientInstanceID is the session's empty-id presence, which no non-empty process heartbeat
// refreshes.
type PresenceRecord struct {
	Session          string
	ClientInstanceID string
	StoredAt         time.Time
}

// Presence reads presence records: ErrNotFound when the process has none, or its record is gone.
type Presence interface {
	Read(ctx context.Context, session, clientInstanceID string) (PresenceRecord, error)
}

// Clock is the time source of the role service. A decision takes time as an input and reads no
// clock itself.
type Clock interface {
	Now() time.Time
}

// GenerationState is the state of the generation object.
type GenerationState string

// The two states of the generation object.
const (
	GenerationMoving  GenerationState = "moving"
	GenerationServing GenerationState = "serving"
)

// GenerationBody is the generation object's body, field for field as rolegeneration's Body. From
// is nil while it is not set and 0 when a move has no source.
type GenerationBody struct {
	Generation uint64
	RecoveryID string
	State      GenerationState
	From       *uint64
	Stamp      *string
}

// GenerationCopy is a body as read, with the opaque token that a Replace conditions on.
type GenerationCopy struct {
	Body  GenerationBody
	Token string
}

// Object is the generation object's boundary. Read answers ErrNoObject or ErrObjectUnreadable
// when it has no copy to give. Replace writes next on the condition that the object is still the
// copy read: ErrObjectConflict otherwise, ErrLowerGeneration for a generation below the read's,
// ErrObjectRefused for a body the object cannot hold, and ErrAnswerLost when whether it wrote is
// unknown. It returns the copy it wrote.
type Object interface {
	Read(ctx context.Context) (GenerationCopy, error)
	Replace(ctx context.Context, read GenerationCopy, next GenerationBody) (GenerationCopy, error)
}

// Class is a write's class. A full store refuses an Ordinary write, which stores nothing, and its
// caller is answered. A Settling write waits and is retried with the same ids until it lands.
type Class string

// The two write classes.
const (
	Ordinary Class = "ordinary"
	Settling Class = "settling"
)

// WriteKind names one kind of write that a decision describes. The registry of write kinds fixes
// the class of each of its kinds; a kind outside the registry has no class.
type WriteKind string

// The write kinds of the registry.
const (
	WriteClaim                WriteKind = "claim"
	WriteRelease              WriteKind = "release"
	WriteReceipt              WriteKind = "receipt"
	WriteInputClaim           WriteKind = "input_claim"
	WriteOwnerClear           WriteKind = "owner_clear"
	WriteHandBackMark         WriteKind = "hand_back_mark"
	WriteReap                 WriteKind = "reap"
	WriteAdapterCut           WriteKind = "adapter_cut"
	WriteRefusalInstall       WriteKind = "recipient_refusal_install"
	WriteNewAdmission         WriteKind = "new_admission"
	WriteSupersedingAdmission WriteKind = "superseding_admission"
	WriteForwardCreation      WriteKind = "legacy_forward_creation"
	WriteControlStart         WriteKind = "control_start"
	WriteMovePrepare          WriteKind = "move_prepare"
	WriteMoveImport           WriteKind = "move_import"
	WriteMoveCommit           WriteKind = "move_commit"
	WriteSendCopy             WriteKind = "send_copy"
	WriteIndexKey             WriteKind = "index_key"
	WriteAdmissionTransition  WriteKind = "admission_transition"
	WriteControlClose         WriteKind = "move_control_close"
	WriteControlResult        WriteKind = "control_result"
	WriteControlEnd           WriteKind = "control_end"
	WriteMoveAbort            WriteKind = "move_abort"
	WriteDrainDelete          WriteKind = "drain_delete"
	WriteRefusalMove          WriteKind = "recipient_refusal_position_move"
	WriteRefusalClear         WriteKind = "recipient_refusal_slot_clear"
	WriteLeaseGrowth          WriteKind = "lease_project_growth"
	WriteFloor                WriteKind = "floor"
	WritePendingSlot          WriteKind = "pending_slot"
	WriteDescriptor           WriteKind = "descriptor"
	WriteForwardTransition    WriteKind = "forward_transition"
	WriteExpiryMarker         WriteKind = "expiry_marker"
	WriteLossMarker           WriteKind = "recovery_loss_marker"
	WriteSenderNotice         WriteKind = "sender_notice"
	WriteRoleWake             WriteKind = "role_wake"
	WriteDeadLetter           WriteKind = "role_dead_letter"
	WriteSuccessionLink       WriteKind = "succession_link"
	WriteSuccessionEnd        WriteKind = "succession_end"
	WriteLegacyBoundary       WriteKind = "legacy_boundary"
	WriteAdmissionPurge       WriteKind = "admission_purge"
	// A full store refuses the move's quiesce, and the move retries as a new attempt.
	WriteMoveQuiesce WriteKind = "move_quiesce"
	// The create, the change to the rebuilt lease and the removal of a recovery's guard.
	WriteRecoveryGuard WriteKind = "recovery_guard"
	// The deletes of the keys of a staged import that no move took.
	WriteStageDisposal WriteKind = "stage_disposal"
	// The clear of a committed import's stages and, last, of its pending import.
	WriteImportCompletion WriteKind = "import_completion"
	// The set, the move and the clear of a role's undecided mark, or of a record that nothing proves. A
	// recovery has no caller to answer, and a refused mark would keep the role closed, so it waits as the
	// guard does that it takes over.
	WriteUndecided WriteKind = "undecided_mark"
	// A copy's own record: in the states pending and told it owes a notice or ends that debt, and as
	// unread it is refused where its bound is reached.
	WriteCopyRecord WriteKind = "copy_record"
	WriteUnreadCopy WriteKind = "unread_copy_record"
	// A suspended session's record, and the mark of a role in it that a take puts before its lease write.
	WriteSuspendRecord  WriteKind = "suspend_record"
	WriteSuspendLeaving WriteKind = "suspend_leaving"
	// The clear of a claim's note once its succession link is decided.
	WriteOwedLinkClear WriteKind = "owed_link_clear"
)

// The write kinds outside the registry. A description of one carries no class, and its writer
// retries it from a new read: a refused probe put, generation stamp, generation copy or complete
// key ends the start's or the move's attempt; a refused forward start ends its serving attempt; a
// refused marker checkpoint, sweep watermark raise, succession checkpoint advance, or delete of a link, of
// a copy's record or of a suspend record leaves the earlier value to the next pass; a refused purge of the
// closing key keeps the start from ready, which asks again; a refused turn is a turn not taken; a refused
// release leaves its turn to end at its stated end; a refused fence is read again and retried within the
// move's deadline, or while the recovery's guard stands; a refused commit mark is read back and written
// again while its own fence is the last message, with no deadline; and a refused unknown mark keeps the
// held command's writers held until it lands.
const (
	WriteProbe                WriteKind = "probe_put"
	WriteGenerationStamp      WriteKind = "generation_stamp"
	WriteGenerationCopy       WriteKind = "generation_copy"
	WriteGenerationComplete   WriteKind = "generation_complete"
	WriteForwardStart         WriteKind = "forward_start"
	WriteMarkerCheckpoint     WriteKind = "marker_checkpoint"
	WriteSweepWatermark       WriteKind = "sweep_watermark"
	WriteSuccessionCheckpoint WriteKind = "succession_checkpoint"
	WriteSuccessionDelete     WriteKind = "succession_link_delete"
	WriteRoleTurn             WriteKind = "role_turn"
	WriteTurnRelease          WriteKind = "role_turn_release"
	WriteMoveFence            WriteKind = "move_fence"
	WriteCommitMark           WriteKind = "commit_mark"
	WriteUnknownMark          WriteKind = "unknown_mark"
	WriteCopyRecordDelete     WriteKind = "copy_record_delete"
	WriteSuspendDelete        WriteKind = "suspend_delete"
	WriteOldPathOpening       WriteKind = "old_path_opening"
)

var writeClasses = [...]struct {
	kind  WriteKind
	class Class
}{
	{WriteClaim, Ordinary},
	{WriteRelease, Ordinary},
	{WriteReceipt, Ordinary},
	{WriteInputClaim, Ordinary},
	{WriteOwnerClear, Ordinary},
	{WriteHandBackMark, Ordinary},
	{WriteReap, Ordinary},
	{WriteAdapterCut, Ordinary},
	{WriteRefusalInstall, Ordinary},
	{WriteNewAdmission, Ordinary},
	{WriteSupersedingAdmission, Ordinary},
	{WriteForwardCreation, Ordinary},
	{WriteControlStart, Ordinary},
	{WriteMovePrepare, Ordinary},
	{WriteMoveImport, Ordinary},
	{WriteMoveCommit, Ordinary},
	{WriteSendCopy, Settling},
	{WriteIndexKey, Settling},
	{WriteAdmissionTransition, Settling},
	{WriteControlClose, Settling},
	{WriteControlResult, Settling},
	{WriteControlEnd, Settling},
	{WriteMoveAbort, Settling},
	{WriteDrainDelete, Settling},
	{WriteRefusalMove, Settling},
	{WriteRefusalClear, Settling},
	{WriteLeaseGrowth, Settling},
	{WriteFloor, Settling},
	{WritePendingSlot, Settling},
	{WriteDescriptor, Settling},
	{WriteForwardTransition, Settling},
	{WriteExpiryMarker, Settling},
	{WriteLossMarker, Settling},
	{WriteSenderNotice, Settling},
	{WriteRoleWake, Settling},
	{WriteDeadLetter, Settling},
	{WriteSuccessionLink, Ordinary},
	{WriteSuccessionEnd, Settling},
	{WriteLegacyBoundary, Ordinary},
	{WriteAdmissionPurge, Settling},
	{WriteMoveQuiesce, Ordinary},
	{WriteRecoveryGuard, Settling},
	{WriteStageDisposal, Settling},
	{WriteImportCompletion, Settling},
	{WriteUndecided, Settling},
	{WriteCopyRecord, Settling},
	{WriteUnreadCopy, Ordinary},
	{WriteSuspendRecord, Ordinary},
	{WriteSuspendLeaving, Ordinary},
	{WriteOwedLinkClear, Settling},
}

// WriteKinds returns every write kind of the registry.
func WriteKinds() []WriteKind {
	kinds := make([]WriteKind, len(writeClasses))
	for i, row := range writeClasses {
		kinds[i] = row.kind
	}
	return kinds
}

// Class returns the kind's class in the registry, or "" for a kind outside it.
func (k WriteKind) Class() Class {
	for _, row := range writeClasses {
		if row.kind == k {
			return row.class
		}
	}
	return ""
}

// ClassOf returns the class of one write that holds writes of the given kinds: none when one of
// them is outside the registry, Settling when every kind is Settling, and Ordinary otherwise, so a
// batch that mixes the two classes is Ordinary.
func ClassOf(kinds ...WriteKind) Class {
	settling := len(kinds) > 0
	for _, kind := range kinds {
		switch kind.Class() {
		case "":
			return ""
		case Ordinary:
			settling = false
		}
	}
	if settling {
		return Settling
	}
	return Ordinary
}

// Write is one write description: a Batch, a Publish or a Purge. Describe returns the class it states and
// the kinds of write it holds.
type Write interface {
	Describe() (Class, []WriteKind)
}

// OpKind is the operation of one key in a batch.
type OpKind string

// The key operations. A create lands only where the key holds no value; an update and a delete
// land only at the revision read; a put lands with no condition. A delete stores a delete marker.
const (
	OpCreate OpKind = "create"
	OpUpdate OpKind = "update"
	OpDelete OpKind = "delete"
	OpPut    OpKind = "put"
)

// KeyOp is one key's operation in a batch, conditioned on the revision read unless it is a put.
type KeyOp struct {
	Op       OpKind
	Key      string
	Value    []byte
	Revision uint64
}

// CreateOp creates key with value where it holds no value.
func CreateOp(key string, value []byte) KeyOp {
	return KeyOp{Op: OpCreate, Key: key, Value: value}
}

// UpdateOp replaces key's value at the revision read.
func UpdateOp(key string, value []byte, revision uint64) KeyOp {
	return KeyOp{Op: OpUpdate, Key: key, Value: value, Revision: revision}
}

// DeleteOp deletes key at the revision read. At revision 0 it lands only where the key was never
// written, so a batch that holds it is conditioned on the key's absence.
func DeleteOp(key string, revision uint64) KeyOp {
	return KeyOp{Op: OpDelete, Key: key, Revision: revision}
}

// PutOp writes key's value with no condition.
func PutOp(key string, value []byte) KeyOp {
	return KeyOp{Op: OpPut, Key: key, Value: value}
}

// Batch is one atomic batch of key operations on one bucket, with the kinds of write it holds and
// the class that ClassOf gives them.
type Batch struct {
	Bucket string
	Kinds  []WriteKind
	Class  Class
	Ops    []KeyOp
	// UnknownSender marks the atomic discharge of a decision whose qualified routing names nobody.
	// The service counts only its acknowledged commit, never a decision attempt.
	UnknownSender bool
}

// MaxBatchOps is the most operations of one batch: a NATS server refuses an atomic batch of more
// messages, unless its max_batch_size says otherwise.
const MaxBatchOps = 1000

// ErrBatchTooLarge refuses a decision whose one atomic batch would need more than MaxBatchOps
// operations.
var ErrBatchTooLarge = errors.New("rolelease: the decision needs more operations than one batch holds")

// NewBatch describes an atomic batch of ops on bucket that holds writes of the given kinds.
func NewBatch(bucket string, kinds []WriteKind, ops ...KeyOp) Batch {
	return Batch{Bucket: bucket, Kinds: kinds, Class: ClassOf(kinds...), Ops: ops}
}

// Describe returns the batch's class and kinds.
func (b Batch) Describe() (Class, []WriteKind) { return b.Class, b.Kinds }

// Purge removes Key's message where its sequence is at most Through, the one that was read, and leaves no
// delete marker. A later put of the key stays.
type Purge struct {
	Bucket  string
	Key     string
	Through uint64
	Kind    WriteKind
	Class   Class
}

// Describe returns the purge's class and its one kind.
func (p Purge) Describe() (Class, []WriteKind) { return p.Class, []WriteKind{p.Kind} }

// Publish is one message: its subject, message id, headers and body, the publication id it
// carries where it carries one, the expected last sequence of its subject where its rule
// conditions on one, its kind and class, and for a send's copy the time at and after which the
// executor stores no copy.
type Publish struct {
	Kind                      WriteKind
	Class                     Class
	Subject                   string
	MsgID                     string
	PublicationID             string
	ExpectLastSubjectSequence *uint64
	Headers                   native.Headers
	Body                      []byte
	StopAt                    time.Time
}

// NewPublish describes one message of the given kind.
func NewPublish(kind WriteKind, subject, msgID string, headers native.Headers, body []byte) Publish {
	return Publish{Kind: kind, Class: ClassOf(kind), Subject: subject, MsgID: msgID, Headers: headers, Body: body}
}

// NewSendCopy describes a send's copy for an admission record created at created: Settling, and
// stopped at created plus CopyWindow.
func NewSendCopy(subject, msgID string, headers native.Headers, body []byte, created time.Time) Publish {
	p := NewPublish(WriteSendCopy, subject, msgID, headers, body)
	p.StopAt = created.Add(CopyWindow)
	return p
}

// Stopped reports whether a store at at would come at or after p's stop time, which every mailbox
// refuses with ErrCopyStopped. Only a send's copy has a stop time, and one described without it is
// always stopped, but for an imported copy, whose wrapper names its original: an original past its
// deadline is imported too, and ends only after that.
func (p Publish) Stopped(at time.Time) bool {
	if p.Kind != WriteSendCopy {
		return false
	}
	if p.StopAt.IsZero() {
		_, wrapper, err := DecodeStoredRoleCopy(p.Body)
		return err != nil || wrapper.Anchor == nil
	}
	return !at.Before(p.StopAt)
}

// WithExpectedLastSubjectSequence returns p conditioned on its subject's last sequence being seq,
// 0 for a subject that holds no message.
func (p Publish) WithExpectedLastSubjectSequence(seq uint64) Publish {
	p.ExpectLastSubjectSequence = &seq
	return p
}

// BindRoleGapPredecessor binds a gap template to the target subject's fresh leader-observed
// predecessor. It replaces both binding headers and the store condition without changing p.
// A retry binds again after reading the subject; a stored duplicate keeps its original binding.
func BindRoleGapPredecessor(p Publish, predecessor uint64) (Publish, error) {
	if predecessor > MaxCounter {
		return Publish{}, fmt.Errorf("%w: predecessor %d is above 2^53-1", ErrInvalidRequest, predecessor)
	}
	headers := make(native.Headers, 0, len(p.Headers)+2)
	for _, field := range p.Headers {
		if field.Name != native.HeaderNatsExpectedLastSubjectSequence && field.Name != native.HeaderRolePredecessor {
			headers = append(headers, field)
		}
	}
	value := native.FormatSequence(predecessor)
	p.Headers = append(headers,
		native.HeaderField{Name: native.HeaderNatsExpectedLastSubjectSequence, Value: value},
		native.HeaderField{Name: native.HeaderRolePredecessor, Value: value},
	)
	return p.WithExpectedLastSubjectSequence(predecessor), nil
}

// Describe returns the publication's class and its one kind.
func (p Publish) Describe() (Class, []WriteKind) { return p.Class, []WriteKind{p.Kind} }

// ExecutorAction is the description of one listener action on the no-lease path, which the role
// service's executor runs: the action's exact recorded target, the canonical envelope, the message
// id, the publication digest that the act stamps on its copy, the holder facts that the action
// recorded before execution (nil where it recorded none), the delivery mode that the action
// recorded, and the deadline at and after which it sends no request.
type ExecutorAction struct {
	Target   string
	Envelope []byte
	MsgID    string
	Digest   native.PublicationDigest
	Holder   *HolderSnapshot
	Mode     SendMode
	Deadline time.Time
}

// ExecutionOutcome is the result of one execution of a listener action.
type ExecutionOutcome string

// The outcomes of an execution. Stored met the action's own copy. Bound met or wrote the action's
// binding, which names another writer's copy or holds the refusal that the act selected. The others
// left no evidence, and the action stays open.
const (
	ExecutionStored       ExecutionOutcome = "stored"
	ExecutionBound        ExecutionOutcome = "bound"
	ExecutionNotSent      ExecutionOutcome = "not_sent"
	ExecutionNoResponders ExecutionOutcome = "no_responders"
	ExecutionUncaptured   ExecutionOutcome = "uncaptured_subject"
	ExecutionTurnRefused  ExecutionOutcome = "turn_refused"
)

// ExecutionResult is an execution's answer: its outcome and, for a stored one, the copy, or for a
// bound one, the binding. DigestOK reports whether the executor's leader read verified a stored
// forward's forward digest, the same fact as EvidenceCopy.DigestOK; its publication stamp is separate.
// DuplicateAt is the time at which the server answered a stored execution as a duplicate of the
// action's own copy, nil for a first store.
type ExecutionResult struct {
	Outcome     ExecutionOutcome
	Copy        *MailboxCopy
	Binding     *FenceBinding
	DigestOK    bool
	DuplicateAt *time.Time
}

// Executor runs listener actions. An execution whose answer is lost returns ErrAnswerLost: its
// effect is unknown.
type Executor interface {
	Execute(ctx context.Context, action ExecutorAction) (ExecutionResult, error)
}
