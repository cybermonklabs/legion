// Package protocol is fan-out's protocol core: what each stored source of ENVOY_NOTIFICATIONS makes,
// decided with no I/O. Both benchmark arms and the production service run it, and the model replay
// drives it one step at a time. A Partition takes one stored source at a time, in stream order, and
// answers the writes the source owes, in the order they are owed, and its new state. It reads no
// clock: every time it weighs is a stored time, or the active-owner stream-time clock its caller
// gives Tick. Where a decision needs a read it cannot make, it holds the source and names the read
// (Pending), and its caller gives the read back through Resume.
//
// Context heads reach the core through ContextRecord, projected by the store's adapter from
// envoy_context_records. FollowStateAt reconstructs a retained position from the head records
// after it; since the change in force at that position is not among them, the first record of each
// change after it takes effect, except a collection record and a registration's head whose
// registration_seq is at or before the position, which repeat the change in force there.
// Authority records use listenerwire's shared codecs, every scope decision calls
// Config.ScopePermits, and every publisher-source decision Config.PublisherSourceAllowed; the core
// reads no store and keeps no private scope rule or lane.
package protocol

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The spec's times the core decides by, each on stored times or the active-owner stream-time
// clock.
const (
	// FreshnessWindow is how long before a GitHub source a pass record decides its authority.
	FreshnessWindow = 60 * time.Second
	// WakeAfter is how long a session has had no presence before a copy to it owes a wake.
	WakeAfter = 60 * time.Second
	// AbsenceLimit is the absence after which a context owes its fenced retirement request.
	AbsenceLimit = 72 * time.Hour
	// AuthorityRewriteInterval is the longest the authority writer leaves a key's set in force
	// without storing it again, so the newest record of a key at or before a source lies within it.
	AuthorityRewriteInterval = 24 * time.Hour
	// RetentionAge is ENVOY_NOTIFICATIONS' age (contracts.DeliveryDuplicateWindow): a record more
	// than RetentionAge and contracts.ClockSkewBound old by fan-out's clock has left the stream.
	RetentionAge = 72 * time.Hour
	// RewakeInterval is how often a marked session's waiting copy owes its owner a wake again, and a
	// held context's release is read again, below ENVOY_NOTIFICATIONS' age so a stopped owner always
	// finds a stored wake.
	RewakeInterval = 24 * time.Hour
)

// Position is a message's place in a stream: the stream's identity and the sequence.
type Position struct {
	StreamID string
	Seq      uint64
}

// Source is one stored message of ENVOY_NOTIFICATIONS as a partition owner read it.
// Its headers never choose a route; GitHub authority uses the event's repository, a
// sender-notice body must pass rolenotice's decoder before any copy, and a message on a writer's
// lane must carry its writer's Nats-Msg-Id and a raw header block of its writer's (laneRefusal).
type Source struct {
	// StreamID is the identity of the stream that stored the source, and Seq its sequence there.
	StreamID string
	// ControlStreamID is ENVOY_CONTROL's identity as the partition's owner read it last, at its
	// activation or after its last writer hold (store.StreamRecords): a pass decides at the source's
	// position only where it names this identity and StreamID.
	ControlStreamID string
	Seq             uint64
	Subject         string
	// StoredAt is the server's stored time of the source.
	StoredAt time.Time
	Header   map[string][]string
	Data     []byte
	// Context is the record a source on a context's head subject holds, as the store's head-record
	// adapter read it; nil on every other subject, and for a message on a head subject that is no
	// record. Its sequence and stored time are the source's.
	Context *ContextRecord
	// HeaderBlock is the raw header block the stream stores for a source the core reads with its
	// block (ReadsHeaderBlock), a writer's lane or a mark, as store.ReadLaneBlock read it again,
	// empty for a message with no headers; nil where no reader read it, which copies such a source
	// nowhere and withholds a mark. Header is nats.go's decoding of the block, which stops at the
	// block's first empty line.
	HeaderBlock []byte
}

// Position is the source's place in its stream.
func (s Source) Position() Position {
	return Position{StreamID: s.StreamID, Seq: s.Seq}
}

// Config is what a partition's owner runs the core with.
type Config struct {
	// Partition is the partition this core decides, of Partitions (native.FanoutPartition).
	Partition  uint32
	Partitions uint32
	// AgentInputAfter is the program's agent_input_after setting, the cut above which an
	// agent-input family source is routed; nil routes none.
	AgentInputAfter *Position
	// Recovery is the source stream's chain of recovery records, read before writers resumed; the
	// zero chain records no restore.
	Recovery listenerwire.RecoveryChain
	// ScopePermits is the contracts' predicate of what a context's scope permits, which decides
	// each copy of an agent input, direct mail, a project-less direct message and a topic, and the
	// projects of a GitHub source's set in force a context sees; required.
	ScopePermits ScopePermits
	// Visibility reads each origin project's visibility, which the core passes to ScopePermits;
	// required.
	Visibility VisibilityReader
	// SourceCheck is the program's ENVOY_FANOUT_SOURCE_CHECK: on, the core judges the publisher an
	// envelope names by PublisherSourceAllowed before it writes any copy or marker of a source; off,
	// it judges none.
	SourceCheck bool
	// PublisherSourceAllowed is the contracts' lane table, native.PublisherSourceAllowed, which
	// production binds; required while SourceCheck is on.
	PublisherSourceAllowed PublisherSourceAllowed
	// FreshnessWindow is how long before a GitHub source a pass record decides its authority, zero
	// for the spec's FreshnessWindow. A model replay sets a shorter one, so the gaps between its
	// server's stored times stand for the model's epochs of the clock.
	FreshnessWindow time.Duration
	// Marks is whether the partition's owner runs the mark step: its activation sets each marked
	// session's view (SetMarked) and then calls MarksLoaded, and until it does the core owes no
	// absence retirement in the partition, since a takeover's saved absence can already be past the
	// bound. A core without it decides absence as one with no marked session does.
	Marks bool
	// RewakeInterval is how often a waiting copy owes its marked session a wake again, and a held
	// context's release is read again, zero for the spec's RewakeInterval. A test sets a shorter one.
	RewakeInterval time.Duration
	// AbsenceBound is the absence after which a context owes its retirement request, zero for the
	// spec's AbsenceLimit. A test sets a shorter one.
	AbsenceBound time.Duration
}

// WriteKind is what a write is.
type WriteKind string

const (
	// WriteCopy is a copy of a source into a session context's mailbox.
	WriteCopy WriteKind = "copy"
	// WriteMarker is a marker in a session context's mailbox: a registration marker or a gap marker.
	WriteMarker WriteKind = "marker"
	// WriteRetirement is the owner's fenced retirement request of an absent context.
	WriteRetirement WriteKind = "retirement"
	// WriteWake is a wake of a session that has had no presence for WakeAfter.
	WriteWake WriteKind = "wake"
	// WriteMark is an owner's mark of Session, the source at Source, P: its caller applies it
	// through the mark core and settles the session's pending view (ResumeMark, SetMarked).
	WriteMark WriteKind = "mark"
	// WriteReadReleased asks whether a held context of a session with a standing mark goes by the
	// absence rule: its caller weighs the context's decoded authority beside the session's record
	// (marks.ReleasedBy) and answers Release where it does.
	WriteReadReleased WriteKind = "read_released"
	// WriteMarkWake is a wake of a marked session on its owner's lane, its payload in MarkWake.
	WriteMarkWake WriteKind = "mark_wake"
)

// RetirementOrigin is what owes a retirement request: OriginAbsence, OriginEndB or OriginMoveBack.
type RetirementOrigin string

const (
	// OriginAbsence is a context's absence past the bound (Partition.Tick).
	OriginAbsence RetirementOrigin = "absence"
	// OriginEndB is an end (b)'s snapshot.
	OriginEndB RetirementOrigin = "end_b"
	// OriginMoveBack is retire's move back.
	OriginMoveBack RetirementOrigin = "move_back"
)

// WakeKind is why a marked session is woken: WakeCopy, WakeRewake or WakeLapse.
type WakeKind string

const (
	// WakeCopy is a copy stored for the session.
	WakeCopy WakeKind = "copy"
	// WakeRewake is a copy still waiting a re-wake interval after the session's last wake.
	WakeRewake WakeKind = "rewake"
	// WakeLapse is the session's presence lapsing while a copy waits.
	WakeLapse WakeKind = "lapse"
)

// MarkWake is a WriteMarkWake's payload: the owner and its lane, the session's oldest waiting copy
// (OldestSeq, its mailbox sequence where a read of ENVOY_MAILBOXES found it, else its source's
// sequence, and OldestAt its stored time), PresenceRev, the stream sequence of the newest presence
// put read for the session, 0 where none was read, and WakeKind.
type MarkWake struct {
	Owner, Lane string
	OldestSeq   uint64
	OldestAt    time.Time
	PresenceRev uint64
	WakeKind    WakeKind
}

// Write is one write a source, a resumed read or a tick owes. Its store builds the message from
// these fields and the source it names.
type Write struct {
	Kind    WriteKind
	Session string
	// Context is the context a copy, marker, retirement or release read is for; empty on a wake.
	Context string
	// Mailbox is a copy's or marker's session mailbox subject (native.SessionMailboxSubject).
	Mailbox string
	// Source is the source a copy copies, the registration record a registration marker stands for,
	// the source a repository_withheld marker withholds, the source a wake is for, a mark's source,
	// or the source of the mark a mark wake is for, P.
	Source Position
	// OriginSubject is a copy's or a mark's stored source subject, and OriginProject a copy's origin
	// project, empty for a source of no project.
	OriginSubject string
	OriginProject string
	// SessionContexts is a copy's Envoy-Session-Contexts: every context of the copy's session the
	// same source is copied to, this one included, in ascending order. A marker carries none.
	SessionContexts []string
	// Marker is a marker's kind: native.MarkerRegistration or native.GapKindRepositoryWithheld.
	Marker string
	// RegistrationOrigin and RegistrationRevision are a registration marker's registration identity,
	// as the head of its registration record names it (listenerwire.CatchupHeadIdentity), a null
	// revision read as the head key's revision the record holds.
	RegistrationOrigin   string
	RegistrationRevision uint64
	// Revision is a retirement request's head-key revision, which catch-up must still read before
	// committing the retirement, and the revision a release read's context was registered at.
	// Fan-out never commits a retirement itself.
	Revision uint64
	// Origin is what owes a retirement request.
	Origin RetirementOrigin
	// Projects are the projects whose wake lanes a wake goes to, each once and in ascending order.
	Projects []string
	// MarkWake is a WriteMarkWake's payload, nil on every other write (markWakeWrite).
	MarkWake *MarkWake
}

// WithheldReason is why a source was withheld from a context it would reach: a GitHub source by the
// repository authority rule, and any source by the publisher-source check.
type WithheldReason string

const (
	// WithheldStale is a source a project of the context's scope is stale for, which owes a
	// repository_withheld marker in that context's mailbox.
	WithheldStale WithheldReason = "repository_withheld"
	// WithheldOutsideProjects is a source whose set in force names no project of the context's scope
	// while each of them is fresh: outside its projects, with no marker.
	WithheldOutsideProjects WithheldReason = "outside_projects"
	// WithheldNotInProject is a source whose event names no repository of its subject's key, with no
	// marker, or names one that no set in force lists, with a marker only in a context a project of
	// whose scope is stale, since that project's answer may list it.
	WithheldNotInProject WithheldReason = "not_in_project"
	// WithheldAmbiguousKey and WithheldPrototypeKey are a source whose event names its payload or repo
	// under keys its readers disagree on (githubevent.ErrAmbiguousKey, githubevent.ErrPrototypeKey):
	// no repository is read from it, so it is withheld from every context with no marker, under the
	// reasons the edge listener counts such a frame under. While the source check is on, a source
	// whose envelope names its source so is withheld under them too: no publisher is read from it,
	// so the lane table cannot judge it, and it is withheld as WithheldForgedSource is.
	WithheldAmbiguousKey WithheldReason = "ambiguous_key"
	WithheldPrototypeKey WithheldReason = "prototype_key"
	// WithheldAuthorityNotRetained is a backfilled source whose authority at its own position needs a
	// record the stream no longer keeps; it owes a repository_withheld marker.
	WithheldAuthorityNotRetained WithheldReason = "authority_not_retained"
	// WithheldForgedSource is a source whose envelope names a publisher the lane table refuses on
	// the subject it was first published on (native.ForgedSourceReason): withheld from every
	// context at once, with no marker. A source decided at its own position or at an earlier one
	// names it once, by no context; a backfill names it by the context it backfills.
	WithheldForgedSource WithheldReason = native.ForgedSourceReason
)

// Withheld is one context a source was withheld from, or the one withholding of a source the
// source check withholds, which names no context.
type Withheld struct {
	// Source is the withheld source: the source decided, or one source of a registration's backfill.
	Source           Position
	Session, Context string
	Reason           WithheldReason
}

// The outcomes of an agent-input family source copied nowhere, the series' outcome labels.
const (
	AgentInputBeforeCut = "before_cut"
	AgentInputMalformed = "malformed"
)

// PendingKind is the read a held source waits for.
type PendingKind string

const (
	// PendingPass holds a GitHub source that no pass record was stored in the FreshnessWindow
	// before: its caller reads, by sequence, the first pass record stored after the source, which a
	// walk back along the pass chain to the source proves first, the authority index it names and
	// the record that index names for each of Pending.Keys where that record is after the source,
	// and resumes with them in stored order. A read that finds no pass record after the source yet
	// holds none, and the source stays held.
	PendingPass PendingKind = "pass"
	// PendingBackfill holds a registration that activates a transfer: its caller reads the retained
	// sources stored after Pending.After and before the registration on Pending.Subjects, and the
	// stream's first sequence, and resumes with them.
	PendingBackfill PendingKind = "backfill"
	// PendingBackfillAuthority holds the same registration while its backfilled GitHub sources wait
	// for the authority at their own positions: its caller reads, by sequence, the first pass record
	// after Pending.Through and the pass chain back from it past Pending.After to a pass stored
	// before Pending.Since, the index each of those passes after Pending.After names, and each of
	// Pending.Keys' chains back from each record those indexes name to its first record before
	// Pending.After, passing every validation record on the way, with the stored time of the
	// stream's first sequence, and resumes with them in stored order. A message a walk names that
	// the stream does not hold is left out of the read only where it is proved aged out; otherwise
	// the read fails and the registration stays held.
	PendingBackfillAuthority PendingKind = "backfill_authority"
)

// Pending is a held source and the read it waits for. Until it resumes, the partition takes no
// further source, so every mailbox keeps source order.
type Pending struct {
	Kind   PendingKind
	Source Position
	// After is the sequence after which the read starts: the held GitHub source's own, or for a
	// backfill the lower of the transfer's start and the agent-input cut, 0 under floor_unknown; for
	// a backfill's authority read, the first backfilled GitHub source's.
	After uint64
	// Before is a backfill's registration sequence, which the read stops before.
	Before uint64
	// Since and Through bound a backfill's authority read: through the first pass record after the
	// last backfilled GitHub source, Through, back to a pass record stored before Since, the start
	// of the freshness window before the first such source.
	Since   time.Time
	Through uint64
	// PassAfter is a pass record after the held source that decides nothing for it: an authority
	// read takes the first pass record after it instead, 0 before any.
	PassAfter uint64
	// Subjects are the subjects a backfill's read takes: its followed subjects and its session's
	// agent-input family.
	Subjects []string
	// Keys are the repository keys whose authority an authority read takes: the held GitHub
	// source's, or each backfilled GitHub source's, in ascending order.
	Keys []string
	// Session and Context are a backfill's registering context.
	Session, Context string
}

// Read is what a caller read for a Pending source.
type Read struct {
	// Sources are the stored messages read, in stored order.
	Sources []Source
	// RaceWrites are the validation records among Sources whose claim the read's check failed, each
	// by its sequence with the sequence of its subject's last real message before it, 0 for none: a
	// walk back along the chain goes on there, not at the message the record expects.
	RaceWrites map[uint64]uint64
	// FirstSeq is the source stream's first sequence, which a backfill under floor_unknown starts
	// before.
	FirstSeq uint64
	// FirstStoredAt is the stored time of the source stream's first sequence, and ReadAt fan-out's
	// clock when the read was made: a backfill's authority read takes a record it needs as no
	// longer retained only where the first sequence's stored time is after it, or where it is more
	// than RetentionAge and contracts.ClockSkewBound older than ReadAt. A stale server's first
	// sequence is at or below the leader's, so its stored time can only make a record look
	// retained.
	FirstStoredAt time.Time
	ReadAt        time.Time
}

// Result is what one source makes.
type Result struct {
	Source Position
	Class  Class
	// Writes are the writes the source owes, in the order they are owed.
	Writes []Write
	// Withheld are the contexts a GitHub source was withheld from.
	Withheld []Withheld
	// ContextLost are the contexts whose state for this source is unknown. Each entry counts one
	// context_lost outcome; that context receives no copy.
	ContextLost []ContextKey
	// AgentInput is AgentInputBeforeCut or AgentInputMalformed for a family source copied nowhere.
	AgentInput string
	// Pending is set when the source is held: its writes come from Resume.
	Pending *Pending
	// Unreadable is why a control record applied nothing, or why a sender notice or a message on a
	// writer's lane was copied nowhere.
	Unreadable error
}

// ContextKey names one context of one session.
type ContextKey struct {
	Session, Context string
}

// Pass is a pass record that decides, which the partition applied: its sequence, its covered time,
// the stored time of ENVOY_NOTIFICATIONS' newest message when its reads began, and the identities
// of ENVOY_CONTROL and ENVOY_NOTIFICATIONS it names, as the checkpoint keeps them
// (FanoutCheckpoint's pass_control_stream_id and pass_stream_id).
type Pass struct {
	Seq                    uint64
	At                     time.Time
	Control, Notifications string
}

// State is a partition's eligibility, authority and absence state as of its last applied source:
// what its owner's state batch stores, and what a new owner recovers it from.
type State struct {
	// Applied is the last source the partition decided.
	Applied Position
	// Contexts is each context of the partition that a record names.
	Contexts map[ContextKey]ContextState
	// Presence is the stored time of each session's newest presence record the owner read.
	Presence map[string]time.Time
	// Authority is each project's repositories in force, each as its authority record names it
	// (authorityRepository), and last successful pass (FanoutAuthorityState, its keys holding the
	// repositories, stored under authority.<partition>.<project>).
	Authority map[string]listenerwire.FanoutAuthorityState
	// LastPass is the newest pass record that decides which the partition applied
	// (FanoutCheckpoint's pass_stream_id, last_pass_seq and last_pass_at); nil before any.
	LastPass *Pass
	// Cut is the agent-input cut mapped to the source identity of the newest family source decided
	// (FanoutCheckpoint's cut_stream_id and cut_seq); nil with no cut or no chain.
	Cut *Position
}

// Clone is a copy of s that shares nothing with it.
func (s State) Clone() State {
	out := s
	out.Contexts = make(map[ContextKey]ContextState, len(s.Contexts))
	for key, ctx := range s.Contexts {
		ctx.Scope.Projects = slices.Clone(ctx.Scope.Projects)
		ctx.Topics = slices.Clone(ctx.Topics)
		ctx.Accepted = slices.Clone(ctx.Accepted)
		ctx.Follows = slices.Clone(ctx.Follows)
		out.Contexts[key] = ctx
	}
	out.Presence = maps.Clone(s.Presence)
	if out.Presence == nil {
		out.Presence = map[string]time.Time{}
	}
	out.Authority = make(map[string]listenerwire.FanoutAuthorityState, len(s.Authority))
	for project, state := range s.Authority {
		state.Keys = slices.Clone(state.Keys)
		state.Unknown = maps.Clone(state.Unknown)
		if state.PassSeq != nil {
			seq := *state.PassSeq
			state.PassSeq = &seq
		}
		out.Authority[project] = state
	}
	if s.LastPass != nil {
		pass := *s.LastPass
		out.LastPass = &pass
	}
	if s.Cut != nil {
		cut := *s.Cut
		out.Cut = &cut
	}
	return out
}

// Partition is one partition's protocol core, for one owner activation: the eligibility,
// authority and absence state it recovered or built, and the absence marks of this activation.
type Partition struct {
	cfg   Config
	state State
	// held is the source a Pending holds, with what its resumption needs.
	held *held
	// tailRead is whether the owner read the presence bucket to its tail in this activation.
	tailRead bool
	// marks is the stream time up to which each context's absence is counted in this activation.
	marks map[ContextKey]time.Time
	// owed is the record each context's retirement request named, so a tick owes one request for
	// each record read.
	owed map[ContextKey]uint64
	// order is every context key in ascending order, rebuilt after a context is added.
	order []ContextKey
	// now is the active-owner stream time of the last tick.
	now time.Time
	// The mark state, which State leaves out, so the checkpoint's shape does not change: each marked
	// session's view, whether the activation's views are loaded (Config.Marks), each held context's
	// release granted under its session's current view and when its release was last read, each
	// marked session's copy ages and last wake, and each presence key's last entry.
	views       map[string]MarkView
	marksLoaded bool
	released    map[ContextKey]time.Time
	releaseRead map[ContextKey]time.Time
	ages        map[string]*sessionAge
	presence    presenceState
}

// held is a source a Pending holds.
type held struct {
	pending Pending
	source  Source
	cls     Classification
	// followers are a held GitHub source's following contexts, as the state at its position says,
	// and repository the repository its event names (eventRepository).
	followers  []ContextKey
	repository eventRepo
	// key and context are a held registration's context and the state it takes once its backfill
	// is resumed, which the partition stores only then, so its state never runs ahead of the
	// source it decided last.
	key     ContextKey
	context ContextState
	// items are a held backfill's planned sources, in stored order, whose GitHub sources wait for
	// the authority read.
	items []backfillItem
}

// errOrder refuses a source out of its stream's order or while another is held.
var errOrder = errors.New("protocol: a source out of order")

// New is a partition's core for an owner activation that recovered state.
func New(cfg Config, state State) (*Partition, error) {
	if cfg.Partitions == 0 || cfg.Partition >= cfg.Partitions {
		return nil, fmt.Errorf("protocol: partition %d of %d", cfg.Partition, cfg.Partitions)
	}
	if cfg.ScopePermits == nil || cfg.Visibility == nil {
		return nil, errors.New("protocol: a core takes the contracts' ScopePermits predicate and a project visibility reader, and one was not given")
	}
	if cfg.SourceCheck && cfg.PublisherSourceAllowed == nil {
		return nil, errors.New("protocol: a core whose source check is on takes the contracts' PublisherSourceAllowed table, and none was given")
	}
	if cfg.FreshnessWindow < 0 {
		return nil, fmt.Errorf("protocol: a freshness window of %s is negative", cfg.FreshnessWindow)
	}
	if cfg.RewakeInterval < 0 {
		return nil, fmt.Errorf("protocol: a re-wake interval of %s is negative", cfg.RewakeInterval)
	}
	if cfg.AbsenceBound < 0 {
		return nil, fmt.Errorf("protocol: an absence bound of %s is negative", cfg.AbsenceBound)
	}
	p := &Partition{
		cfg:         cfg,
		state:       state.Clone(),
		marks:       map[ContextKey]time.Time{},
		owed:        map[ContextKey]uint64{},
		views:       map[string]MarkView{},
		released:    map[ContextKey]time.Time{},
		releaseRead: map[ContextKey]time.Time{},
		ages:        map[string]*sessionAge{},
		presence:    newPresenceState(),
	}
	p.reorder()
	return p, nil
}

// State is the partition's state as of its last decided source, a copy the caller may keep.
func (p *Partition) State() State {
	return p.state.Clone()
}

// Context is the state of the context key as of the last decided source, and false where no head
// has spoken for it: what the head-record adapter reads beside a later head of it (its scope and
// its topics' texts) need not be read again. The slices it holds are the partition's, read only.
func (p *Partition) Context(key ContextKey) (ContextState, bool) {
	st, ok := p.state.Contexts[key]
	return st, ok
}

// Pending is the held source's read, or nil when no source is held.
func (p *Partition) Pending() *Pending {
	if p.held == nil {
		return nil
	}
	pending := p.held.pending
	return &pending
}

// Step decides src, the next stored source of the partition's stream. A source the core holds
// answers a Result with Pending set, and the partition takes no further source until Resume
// decides it.
func (p *Partition) Step(src Source) (Result, error) {
	if p.held != nil {
		return Result{}, fmt.Errorf("%w: source %d while %d is held", errOrder, src.Seq, p.held.source.Seq)
	}
	if src.StreamID == p.state.Applied.StreamID && src.Seq <= p.state.Applied.Seq {
		return Result{}, fmt.Errorf("%w: source %d at or below the applied %d", errOrder, src.Seq, p.state.Applied.Seq)
	}
	return p.step(src)
}

// Resume decides the held source with read, what its caller read for its Pending. A pass read
// that holds no pass record leaves the source held.
func (p *Partition) Resume(read Read) (Result, error) {
	if p.held == nil {
		return Result{}, errors.New("protocol: no source is held")
	}
	return p.resume(read)
}

// sessionPartition reports whether sid is a session of this partition.
func (p *Partition) sessionPartition(sid string) bool {
	return native.FanoutPartition(sid, p.cfg.Partitions) == p.cfg.Partition
}
