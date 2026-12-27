// Package scan is fan-out's partition-scanning arm: each partition's owner reads every source of
// ENVOY_NOTIFICATIONS through one fixed durable of its own (Durable), and decides and copies the
// sources of its partition's sessions itself. A replica (Arm) contends for each partition no live
// owner holds, and runs each partition it acquires (Partition).
//
// # One partition's owner
//
// A partition's owner acquires the partition in the store's ordered steps (Contend, then the
// Acquisition's TakeOwnerKey, InstallCopyFence, InstallMailboxFence and Activate). It then
// recovers: the copy writer reads where the partition's rebuild starts and ends
// (store.CopyWriter.Recover), the owner reads the partition's state from envoy_fanout as of its
// checkpoint, and the writer hands it each source of the rebuild (Partition.RebuildStep), the
// Partition being the rebuild's arm (store.RebuildArm); Start then opens its durable and readers.
// From then on it processes its durable's sources serially, in stream order, through the protocol
// core (protocol.Partition) and the store. A writer hold that comes with a restore has the live
// owner recover in place under its own term while both fences still name it
// (Partition.RecoverAfterHold), rebuilding to the source it had reached. The owner of partition 0
// also runs the authority writer (store.AuthorityWriter), and counts each source once in the stored
// series (Arm.Stored). Each owner runs its presence and positions readers, each through the
// partition's provisioned reader durable (ReaderDurable) reset to the position its checkpoint
// names, the backfill executor and its absence checks, which request the retirement of each
// context absent past the limit. No owner keeps a connection, consumer or durable for any
// recipient: one storage connection serves every partition of a replica, and one durable on
// ENVOY_NOTIFICATIONS and one on each bucket each partition.
//
// # Retried acquisitions
//
// An arm attempts each partition no live owner holds at its next liveness round, unless its last
// attempts at the partition stored their copy fence's version and made no owner
// (store.ErrCopyFenceStored): each such failure extends a streak that sets when the next attempt
// may start (AcquisitionRetries), 1, 2, 4 and 8 s after the starts of the attempts that failed, then
// each 10 s until 120 s from the streak's first failure, then each 15 minutes, with at most one fast
// phase in any hour, so a partition that fails at every attempt costs at most 20 copy-fence
// versions in an hour of each replica. The liveness reads keep their rhythm meanwhile, and an
// attempt that stored nothing waits for nothing. A liveness read that finds another replica holding
// the partition, and the end of an owner of the replica's that held it for an hour, end the streak.
//
// # A source's two steps
//
// Each source is processed in two steps, which the model of delivery promises names and its
// replay stops between. CopyStep decides the next source and stores every copy and marker it owes:
// the checkpoint and every acknowledgement stay where they were. CommitStep commits the state batch
// with the checkpoint through the last source every copy of which is stored, and then acknowledges
// each delivery that checkpoint covers. Run takes both steps in turn, CommitStep once each
// checkpoint interval, so a checkpoint carries every source settled in its second, and at once
// whenever the owner's window is full and a commit makes room in it (below).
//
// # Full streams and the window
//
// A copy or marker the stream refuses, ENVOY_MAILBOXES full among the causes, leaves its source
// unsettled under its copy id, stored again under the same id later: the partition copies nothing
// past it, and the checkpoint stays at the last source before the first unsettled one, so nothing
// is dropped. A control write partition 0 could not store, a write of an authority pass, holds the
// partition the same way, past the last source it had decided when the write was refused, until a
// pass stores. An owner holds at most Config.Batch decided sources above its committed checkpoint,
// settled or not, and takes no further source while it holds that many; where the first of them
// is settled, it commits a checkpoint at once rather than at its next interval. Settled sources
// count, since a nonce key that a source's store again created leaves envoy_fanout only at a
// committed checkpoint that passes the source (store.Owner.Checkpoint), and a draining partition
// settles far more sources in a second than its steady rate. So while the partition is held, its
// owner goes on deciding sources until Batch sit above its checkpoint, and pulls no further source
// until the first settles. Writes go on in source order once the stream accepts.
//
// # Context records
//
// A context's head reaches the core only through the store's head-record adapter
// (store.HeadRecords), which each owner reads envoy_context_records through, at the bucket stream's
// leader on the owner's own connection: a message on a head subject is a record only when the
// bucket's source stored it, and a head the context takes copies by needs its authority parts and
// its topics' texts read. An owner recovers each context's state from envoy_fanout, its topics by
// digest, and reads its scope and texts again from the bucket. The epoch of the bucket's source the
// adapter knows is the one ENVOY_NOTIFICATIONS' source names, by catch-up's rule
// (store.ReadContextEpoch), which the owner reads at its activation and again at each recovery in
// place, and its adapter again for a head of an epoch it does not know. A registration the core
// would apply with no position is confirmed first. Outside a session hold, a witness or
// confirmation write that fails holds its source, and the partition with it, until it is stored. A
// head of a session of the partition whose reads the bucket or resolver does not answer yet holds
// its session (below), not the partition. Where the core holds no state of its context and the
// owner cannot read the head's value either, as for a head of an epoch catch-up's rule does not
// give even when read again, the context's value is held, unread: it holds the hold position alone
// (listenerwire.FanoutContextState), and is written only while it carries one.
//
// # Session holds
//
// A session has at most one hold, whatever holds it, carrying its causes, each keyed by its cause
// (protocol.HoldCauses) and the context it names (Partition.HoldSession, Partition.EndHoldCause):
// unavailable stands on a context whose head the owner cannot resolve, from that head on, until
// the head resolves, a registration that replaces the context commits after it, or it resolves
// unknown; hydration stands on a saved registered context whose authority or topic text could not
// yet be verified from the bucket: it begins unpositioned at activation, positions at the first
// real source above the checkpoint, keeps the durable replay baseline intact while CurrentState and
// CurrentContext reconstruct live heads through the checkpoint, and clears once hydration verifies
// or ordered replay supersedes the context. While a cause stands, the owner decides every source
// as ever and stores none of the session's copies and markers, and puts none of the session's
// heads into the replay baseline, so the session's
// state stays as it was at the hold position; the session's queued writes not stored yet leave the
// queue and enter the hold. Each context a cause began on records the hold position, the earliest
// source the hold holds back, and its start in its value in envoy_fanout (hold_stream_id,
// hold_seq, hold_at), written in the checkpoint batch that passes the held source and in every
// batch after: so the checkpoint and the acknowledgements go on past held sources, which a crash
// before that batch leaves unacknowledged. A cause that ends while another stands changes neither.
// Once the last cause ends, the drain decides the held sources again, from the session's lowest
// hold position on, in order, with a core of the session's own (protocol.Partition.ForkSession),
// whose state is the session's at the hold position and which takes each pass after a repository
// event to decide it; it reads them beside the owner's steps, so a long hold delays no other
// session; its writes go through the write path of live ones, a write a full stream refuses
// waiting unsettled; a context whose cause a replacing registration ended copies nothing until that
// registration; and once retention has passed the held source and the retention marker of its gap
// is stored in each registered mailbox of the session, the hold position is the first retained
// source. Before the drain acts on a held registration's pair, the owner resolves it, writes its
// witness where the third or fourth row requires one, then confirms it where needed. A failed
// witness or confirmation write on a hold path keeps only that session held; in decide it holds
// the partition. The session leaves the hold only once the drain has decided every source through
// the partition's live position and every write it made is stored, when the session's state becomes
// the drain's (protocol.Partition.JoinSession); the hold positions leave the values only in the
// first checkpoint batch whose state holds that. Causes are not stored: each activation resolves
// again the head at each stored hold position, through its checkpoint, before its first decision,
// and begins the cause again on each context that still cannot resolve, keeping the stored
// position and start; a resolution whose read fails is read again and ends no hold. A hold whose
// causes all resolved drains from its stored position. Partition.HoldPosition answers the lowest
// hold position, stored or not.
//
// A session is pending while a mark of it at a source is undecided (Partition.SetPending,
// Partition.EndPending): its absence retirement requests wait, the retire step's still publish and
// it calls the retire-end hook as for any session (Partition.Retire), its wakes are as any
// session's, and the checkpoint does not pass the mark's source until EndPending or until the
// window holds Config.Batch sources above the checkpoint, where it passes it, calls
// Config.BatchBoundReached with the session, and the session stays pending; a mark's source the
// checkpoint has passed already holds nothing. The view is not stored.
//
// Each turn of an owner ends by publishing the sessions it holds, each hold's start, position and
// that position's stored time (Partition.HeldSessions), which it reads from ENVOY_NOTIFICATIONS
// each time the position moves; the replica's hold gauges read that publication and the presence
// readers' (Arm.HeldSessions), from the scrape's goroutine, and never the owner's own state.
//
// # The retire route
//
// Each owner, in either arm, subscribes its partition's retire route (RetireSubject) at the end of
// Start and drains it at Close, so a partition no owner runs has no responder there. A retire that
// reaches the owner, on the route or from its own arm (Arm.Retire), waits for the owner's next turn
// (Run, Turn) and takes the retire step on the owner's goroutine (Partition.Retire), which answers
// it; a retire the owner does not take before it closes gets no answer. Arm.Retire is the replica's
// retire of a session: the step of its own owner of the session's partition, or a request on the
// partition's route to the replica that owns it, where no responder or no answer is not done.
package scan

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

// Durable is the name of partition's durable on ENVOY_NOTIFICATIONS, envoy-fanout-p<partition>:
// the one consumer the partition's owner reads every source through. Provisioning makes it
// (ConsumerConfig); fan-out never creates a durable.
func Durable(partition uint32) string {
	return "envoy-fanout-p" + strconv.FormatUint(uint64(partition), 10)
}

// AckWait is how long partition's durable leaves a delivery unacknowledged before it delivers the
// source again. An owner acknowledges a source once a checkpoint passes it, within a second of its
// copies; an owner that drains or stops hands back the deliveries it holds at once
// (store.Owner.Release), and after a takeover the new owner reads the sources a former owner's
// deliveries hold directly from the stream (store.Owner.ReadSkipped) rather than wait for this.
const AckWait = 30 * time.Second

// MaxAckPending is the most deliveries partition's durable leaves unacknowledged at once: an owner
// pulls no further source while the sources it has taken above its committed checkpoint, decided
// or not, number Config.Batch.
const MaxAckPending = 10000

// ConsumerConfig is partition's durable on ENVOY_NOTIFICATIONS as provisioning declares it: named
// Durable(partition), from the stream's first source, with cumulative acknowledgements, which the
// owner gives in the order it holds its deliveries and never past its checkpoint
// (store.Owner.Hold), and with no filter, so it delivers every subject the stream captures.
func ConsumerConfig(partition uint32) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:       Durable(partition),
		Description:   "fan-out's scan of partition " + strconv.FormatUint(uint64(partition), 10),
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckAllPolicy,
		AckWait:       AckWait,
		MaxAckPending: MaxAckPending,
	}
}

// ReaderDurable is the name of partition's durable on bucket's stream, one of envoy_presence and
// envoy_session_positions, envoy-fanout-<bucket>-p<partition>: the one consumer the partition's
// owner reads that bucket through, in either arm. Provisioning makes it (ReaderConsumerConfig);
// fan-out never creates a durable.
func ReaderDurable(bucket string, partition uint32) string {
	return "envoy-fanout-" + bucket + "-p" + strconv.FormatUint(uint64(partition), 10)
}

// ReaderConsumerConfig is partition's durable on bucket's stream as provisioning declares it: named
// ReaderDurable(bucket, partition), filtered on the bucket's keys, delivering every message the
// stream holds from the sequence its owner resets it to at each activation and takeover
// (store.Owner.ReadPresence, store.Owner.ReadPositions), taking no acknowledgement and never
// removed for inactivity, so an owner outage keeps it.
func ReaderConsumerConfig(bucket string, partition uint32) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:       ReaderDurable(bucket, partition),
		Description:   "fan-out's reader of " + bucket + " for partition " + strconv.FormatUint(uint64(partition), 10),
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckNonePolicy,
		FilterSubject: "$KV." + bucket + ".>",
	}
}

// Config is what a replica's scan arm, and each partition owner it runs, runs with.
type Config struct {
	// Partitions is the partition count (native.FanoutPartition), at least 1.
	Partitions uint32
	// Holder is the replica, by its pod name, which every record of its terms names.
	Holder string
	// Serving checks the connected hub before any owner is acquired or write is submitted.
	Serving func(context.Context) error
	// ContextCap is the deployment's context cap, which each copy's Envoy-Session-Contexts keeps
	// (store.WriterConfig.ContextCap).
	ContextCap int
	// TTL is each copy's and marker's Nats-TTL, 0 for store.CopyTTL (store.WriterConfig.TTL).
	TTL time.Duration
	// Records reads the chains of recovery records, nil for each stream's configuration
	// (store.WriterConfig.Records).
	Records store.RecoveryRecords
	// ScopePermits is the contracts' scope predicate (native.ScopePermits), which the core asks with
	// each project's visibility from the pass records; required.
	ScopePermits protocol.ScopePermits
	// SourceCheck and PublisherSourceAllowed are the core's publisher-source check and the lane
	// table it judges by (protocol.Config.SourceCheck, protocol.Config.PublisherSourceAllowed),
	// which each owner the replica runs takes; the table is required while the check is on.
	SourceCheck            bool
	PublisherSourceAllowed protocol.PublisherSourceAllowed
	// AgentInputAfter is the agent-input cut, above which the daemon's agent-input family is
	// routed; nil routes none.
	AgentInputAfter *protocol.Position
	// FreshnessWindow is the core's freshness window (protocol.Config.FreshnessWindow), zero for the
	// spec's 60 s.
	FreshnessWindow time.Duration
	// AbsenceLimit and WakeAfter override the protocol's stored-time bounds; zero keeps its constants.
	AbsenceLimit, WakeAfter time.Duration
	// RetirementResendEvery overrides the owner's retirement retry interval; zero keeps its constant.
	RetirementResendEvery time.Duration
	// Authority is partition 0's authority writer's configuration: its projects, Cipher and
	// account, and its reader of each project's visibility, required, and its intervals. The arm
	// fills its Stored from the state partition 0's owner recovers, and runs a pass at once on taking
	// the partition and each PassEvery after.
	Authority store.AuthorityConfig
	// CheckpointEvery, LivenessEvery and FenceRefreshEvery are each owner's intervals
	// (store.Config), 0 for the store's constants.
	CheckpointEvery, LivenessEvery, FenceRefreshEvery time.Duration
	// ContendEvery is how often the replica looks for partitions no live owner holds, 0 for
	// store.LivenessReadEvery.
	ContendEvery time.Duration
	// RetryEvery is how long an owner waits before it stores an unsettled source's copies again,
	// and reads again for a source the core holds; 0 for DefaultRetryEvery.
	RetryEvery time.Duration
	// Batch is the most decided sources each owner holds above its committed checkpoint, settled or
	// not: one that holds Batch pulls no further source, and commits a checkpoint at once where the
	// first of them is settled; a pull asks for no more deliveries than the room left. 0 for
	// DefaultBatch.
	Batch int
	// Clock is the clock the owners' intervals run on; nil is clock.Real.
	Clock clock.Clock
	// Logger takes what the arm reports and does not stop for; nil is slog.Default.
	Logger *slog.Logger
	// ClockSkew is the replica's reading of its clock against the NATS servers'
	// (store.ClockSkew), which every owner the replica runs shares; nil for one of the arm's own,
	// or of the owner's own where Activate runs one alone.
	ClockSkew *store.ClockSkew
	// ValidationClaims are the replica's checks of validation records (store.ValidationClaims),
	// which every owner the replica runs shares, so each record is checked once in the replica; nil
	// for the arm's own, or the owner's own where Activate runs one alone.
	ValidationClaims *store.ValidationClaims
	// Pinned is the replica's pinned connection (store.PinnedClient), which every owner the replica
	// runs confirms each registration on (store.Config.Pinned); an owner confirms none without it,
	// and holds the registration's source.
	Pinned *store.PinnedClient
	// Unreadable is each owner's store.Config.Unreadable, the replica's
	// envoy_unreadable_subject_total, which the guard's reads count on; nil counts nothing.
	Unreadable *metrics.Counter
	// LandingWait is the replica's envoy_fanout_landing_wait_seconds, by partition and wait: each
	// owner's rebuild sets its partition's wait="boundary" series to how long it has waited for its
	// restore boundary, on the owner's clock, and to 0 once it is read (Partition.BoundaryWait).
	// nil exports nothing.
	LandingWait *metrics.FixedGauge
	// WakesRefused is the replica's envoy_fanout_wakes_refused_total, which counts each wake
	// ENVOY_NOTIFICATIONS refuses: for room, for no stream capturing its lane, or for any other
	// cause; nil counts nothing.
	WakesRefused *metrics.Counter
	// BeforePull, which only a test sets, runs before each pull of an owner's durable, which goes
	// out once it answers nil: a test holds the owner's pulls back with it.
	BeforePull func(ctx context.Context) error
	// AfterOwnerKey, which only a test sets, is each owner's contender's store.Config.AfterOwnerKey,
	// and the read-once arm's router's.
	AfterOwnerKey func(ctx context.Context, partition uint32) error
	// MarksHooks, which only a test sets, are each owner's test seams of its reads (MarksHooks).
	MarksHooks MarksHooks
	// HoldHooks, which only a test sets, are each owner's test seams of its session holds
	// (HoldHooks).
	HoldHooks HoldHooks
	// RetireEnd is the replica's retire-end hook, which each owner's retire step calls on its
	// goroutine with the session once its heads view holds the session's contexts retired
	// (Partition.Retire); nil answers done.
	RetireEnd func(ctx context.Context, sid string) (bool, error)
	// BatchBoundReached is the replica's batch-bound hook, which each owner calls on its goroutine
	// with each pending session (Partition.SetPending) whose mark's source the batch bound lets its
	// checkpoint pass before EndPending, once for each pending view; nil does nothing.
	BatchBoundReached func(sid string)
	// LagReadEvery is how often each owner reads its partition's oldest owed source again after its
	// acquisition (Partition.ReadOwedNow), 0 for DefaultLagReadEvery, on LagClock.
	LagReadEvery time.Duration
	// LagClock is the clock the timer of each owner's lag read runs on, which a test moves by hand;
	// nil is Clock.
	LagClock clock.Clock
	// OnDecided, which only the benchmark's program and tests set, takes each source an owner's
	// core decides, on the owner's goroutine, so it returns at once; nil takes none.
	OnDecided func(Decision)
	// Omit, which only the omitted-source fault build sets, selects sources an owner treats as
	// routed to no context: their core never sees them, no count or decision takes them, and the
	// checkpoint passes them, so they stand for a source fan-out lost with no trace. nil selects
	// none.
	Omit func(subject string, seq uint64) bool
}

// DefaultRetryEvery is Config.RetryEvery's default.
const DefaultRetryEvery = 250 * time.Millisecond

// DefaultBatch is Config.Batch's default.
const DefaultBatch = 256

// Decision is one source as a partition owner's core decided it, which Config.OnDecided takes,
// once for each decision: a source the core holds for a read is taken held when the core takes it,
// and again once the read resumes it, and a source a rebuild decides again is taken again.
type Decision struct {
	// Arm is ArmScan, or ArmRouter for an owner the router hands its sources (ActivateRouted).
	Arm       string
	Partition uint32
	Seq       uint64
	Subject   string
	// Family is the source's class (protocol.Classify).
	Family protocol.Class
	// Decision is DecisionCopied where the core copies the source to a context, DecisionWithheld
	// where it copies it to none and withholds it from one, DecisionHeld where it holds it for a
	// read, and DecisionNone otherwise.
	Decision string
	// Reason is a withheld source's reasons (protocol.WithheldReason), each once, in ascending order
	// and comma-separated; a held source's read (protocol.PendingKind); and for a source of neither
	// that the core copies nowhere, its agent-input outcome, why its record or notice is unreadable
	// or its lane message is no message of the lane's writer, or why its subject is unroutable,
	// where the core names one.
	Reason string
	// Recipients are the contexts the core copies the source to, each once, in its copies' order,
	// and Withheld each context it withholds the source from, with why. A registration whose
	// transfer the core backfills (protocol.PendingBackfill) has the copies and withholdings of the
	// sources it backfills.
	Recipients []protocol.ContextKey
	Withheld   []protocol.Withheld
}

// The arms a Decision names.
const (
	ArmScan   = "scan"
	ArmRouter = "router"
)

// The decisions a Decision names.
const (
	DecisionCopied   = "copied"
	DecisionWithheld = "withheld"
	DecisionHeld     = "held"
	DecisionNone     = "none"
)

// check refuses a configuration the arm cannot run with, naming what is missing.
func (cfg Config) check() error {
	switch {
	case cfg.Partitions == 0:
		return errors.New("scan: the arm's configuration names no partition count")
	case cfg.Holder == "":
		return errors.New("scan: the arm's configuration names no holder")
	case cfg.ScopePermits == nil:
		return errors.New("scan: the arm's configuration has no scope predicate")
	case cfg.RetryEvery < 0 || cfg.ContendEvery < 0 || cfg.Batch < 0:
		return errors.New("scan: an interval or the batch of the arm's configuration is negative")
	}
	return nil
}

func (cfg Config) logger() *slog.Logger { return cmp.Or(cfg.Logger, slog.Default()) }

func (cfg Config) clock() clock.Clock { return cmp.Or[clock.Clock](cfg.Clock, clock.Real()) }

// withShared is cfg with a ClockSkew and ValidationClaims of its own where it names none.
func (cfg Config) withShared() Config {
	if cfg.ClockSkew == nil {
		cfg.ClockSkew = store.NewClockSkew(cfg.logger().With("holder", cfg.Holder))
	}
	if cfg.ValidationClaims == nil {
		cfg.ValidationClaims = &store.ValidationClaims{}
	}
	return cfg
}

func (cfg Config) mayServe(ctx context.Context) error {
	if cfg.Serving == nil {
		return nil
	}
	return cfg.Serving(ctx)
}

// Counts are what a replica's owners counted since it started.
type Counts struct {
	// Stored is each source partition 0's owners took, each once: the stored series.
	Stored uint64
	// Receipts, RefusedReceipts and DeliveredAgain are the positions readers' counts
	// (store.PositionReader).
	Receipts, RefusedReceipts, DeliveredAgain uint64
	// CopyWriter distinguishes proven foreign identities from unconfirmed duplicate replies.
	ForeignDuplicates, UnconfirmedDuplicates, MsgIDRefused uint64
	// RefusedSenderNotices counts decoder refusals at the addressed owner during live processing,
	// not recovery replay; each owner's activation starts at zero.
	RefusedSenderNotices uint64
	Maxima
}

func (c *Counts) add(o Counts) {
	c.Stored += o.Stored
	c.Receipts += o.Receipts
	c.RefusedReceipts += o.RefusedReceipts
	c.DeliveredAgain += o.DeliveredAgain
	c.ForeignDuplicates += o.ForeignDuplicates
	c.UnconfirmedDuplicates += o.UnconfirmedDuplicates
	c.MsgIDRefused += o.MsgIDRefused
	c.RefusedSenderNotices += o.RefusedSenderNotices
	c.Maxima.Add(o.Maxima)
}

// Maxima are, by partition, the largest readings of any activation of the partition's owner a
// replica ran.
type Maxima struct {
	// MaxUnsettled is the most decided sources that were not settled at once.
	MaxUnsettled map[uint32]int
	// MaxAboveCheckpoint is the most decided sources above the partition's committed checkpoint at
	// once, settled or not: the window Config.Batch bounds.
	MaxAboveCheckpoint map[uint32]int
	// MaxCommitLagMillis is the longest, in milliseconds, that the owner held a full window after it
	// found the window's first source settled, until a commit passed that source: a commit at once
	// keeps it short, and an owner that waited for its checkpoint interval would stretch it towards
	// a second.
	MaxCommitLagMillis map[uint32]int
	// MaxCommitsPerSecond, MaxLiveNonces and MaxNonceMarkers are the most the owner wrote to
	// envoy_fanout at once: checkpoint commits within one second, nonce keys holding a value, and
	// purge markers of nonce keys whose TTL had not lapsed (store.Peaks).
	MaxCommitsPerSecond, MaxLiveNonces, MaxNonceMarkers map[uint32]int
}

// Add keeps, for each partition of each of o's readings, the larger of its reading there and m's.
func (m *Maxima) Add(o Maxima) {
	for _, reading := range []struct {
		into *map[uint32]int
		from map[uint32]int
	}{
		{&m.MaxUnsettled, o.MaxUnsettled},
		{&m.MaxAboveCheckpoint, o.MaxAboveCheckpoint},
		{&m.MaxCommitLagMillis, o.MaxCommitLagMillis},
		{&m.MaxCommitsPerSecond, o.MaxCommitsPerSecond},
		{&m.MaxLiveNonces, o.MaxLiveNonces},
		{&m.MaxNonceMarkers, o.MaxNonceMarkers},
	} {
		for partition, n := range reading.from {
			if *reading.into == nil {
				*reading.into = map[uint32]int{}
			}
			(*reading.into)[partition] = max((*reading.into)[partition], n)
		}
	}
}

// Arm runs the replica's acquired partitions. A partition whose owner stopped at a skipped
// sequence stays stopped in its owner key, in the phase damaged: its owner holds it there while
// this replica lives, and a replica that takes it after a loss of this one holds it too, until the
// damage ends (Partition.Run, store.Owner.HoldDamaged). A local damage hold prevents the replica
// from acquiring a partition whose owner stopped at a broken lead until a read of the lead finds it
// ended. The damage alert requests operator investigation; the arm starts no restore.
type Arm struct {
	conn *nats.Conn
	cfg  Config
	log  *slog.Logger

	mu sync.Mutex
	// owned is each partition the arm runs now; acquiring is each partition whose acquisition is
	// under way; ended counts what the partitions it ran before counted; damaged holds each
	// partition whose owner stopped at a broken lead.
	owned     map[uint32]*Partition
	acquiring map[uint32]time.Time
	ended     Counts
	damaged   map[uint32]*store.DamageHold
	retries   AcquisitionRetries
	runs      sync.WaitGroup
	// running is whether Run is running.
	running atomic.Bool
}

// New is the scan arm of cfg on conn, a connection as fan-out's storage user, which every owner of
// the replica shares, as it shares the replica's ClockSkew and ValidationClaims.
func New(conn *nats.Conn, cfg Config) (*Arm, error) {
	if err := cfg.check(); err != nil {
		return nil, err
	}
	cfg = cfg.withShared()
	return &Arm{conn: conn, cfg: cfg, log: cfg.logger(), owned: map[uint32]*Partition{}, acquiring: map[uint32]time.Time{}, damaged: map[uint32]*store.DamageHold{}}, nil
}

// ClockSkew is the replica's reading of its clock against the NATS servers', which every owner the
// arm runs shares (Config.ClockSkew).
func (a *Arm) ClockSkew() *store.ClockSkew { return a.cfg.ClockSkew }

// PutReadiness puts body through the current owner of partition zero, if this replica owns it.
func (a *Arm) PutReadiness(ctx context.Context, body []byte) error {
	a.mu.Lock()
	p := a.owned[0]
	a.mu.Unlock()
	if p == nil {
		return nil
	}
	return p.owner.PutReadiness(ctx, body)
}

// Owned is each partition the arm runs now, in ascending order.
func (a *Arm) Owned() []uint32 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Sorted(func(yield func(uint32) bool) {
		for p := range a.owned {
			if !yield(p) {
				return
			}
		}
	})
}

// Counts are what the arm's owners counted, those it runs now and those it ran before.
func (a *Arm) Counts() Counts {
	a.mu.Lock()
	defer a.mu.Unlock()
	total := a.ended
	for _, p := range a.owned {
		total.add(p.Counts())
	}
	return total
}

// TakeWindowMaxAboveCheckpoint ends the current timed window of each partition the arm runs, and
// answers, by partition, the most decided sources above its committed checkpoint at once in that
// window (Partition.TakeWindowMaxAboveCheckpoint), none where the arm runs no partition.
func (a *Arm) TakeWindowMaxAboveCheckpoint() map[uint32]int {
	a.mu.Lock()
	defer a.mu.Unlock()
	// An owner that ended inside the window contributes nothing to it.
	taken := make(map[uint32]int, len(a.owned))
	for partition, p := range a.owned {
		taken[partition] = p.TakeWindowMaxAboveCheckpoint()
	}
	return taken
}

// HeldSessions are the sessions held by each partition the arm runs now, as each owner published
// them (Partition.HeldSessions), each with whether it has presence at now by the owner's presence
// reader (store.PresenceReader.Present). A partition the arm no longer runs, lost or released,
// gives none. It reads nothing of an owner but what the owner published, so it is safe from any
// goroutine.
func (a *Arm) HeldSessions(now time.Time) []HeldSession {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []HeldSession
	for _, p := range a.owned {
		for _, h := range p.HeldSessions() {
			h.Present = p.presence.Present(h.SID, now)
			out = append(out, h)
		}
	}
	return out
}

// Run starts an acquisition of each eligible partition with none under way each round,
// concurrently and without an initial delay. A round waits for no acquisition, so the next one
// reads the liveness keys one read interval after it, and a partition whose key ages out a read
// after another's is taken while the other's takeover still runs. The round's liveness snapshot
// only selects candidates; each acquisition checks liveness again with its opening reads before
// attempting the owner-key compare-and-set. Local damage holds are reconsidered before candidate
// selection. Cancellation waits for every started acquisition and owner loop, leaving acquired
// partitions for Drain.
func (a *Arm) Run(ctx context.Context) error {
	if !a.running.CompareAndSwap(false, true) {
		return errors.New("scan: the arm runs already")
	}
	defer a.running.Store(false)
	js, err := jetstream.New(a.conn)
	if err != nil {
		return fmt.Errorf("scan: open JetStream: %w", err)
	}
	every := cmp.Or(a.cfg.ContendEvery, store.LivenessReadEvery)
	clk := a.cfg.clock()
	next := clk.NewTimer(every)
	defer next.Stop()
	var liveness jetstream.KeyValue
	for {
		if liveness == nil {
			liveness = a.openLiveness(ctx, js)
		}
		if liveness != nil {
			a.contend(ctx, liveness)
		}
		select {
		case <-ctx.Done():
			a.runs.Wait()
			return nil
		case <-next.C():
		}
		next.Reset(every)
	}
}

func (a *Arm) openLiveness(ctx context.Context, js jetstream.JetStream) jetstream.KeyValue {
	open, cancel := context.WithTimeout(ctx, store.OpenRequestWait)
	defer cancel()
	liveness, err := js.KeyValue(open, topology.FanoutLivenessBucket)
	if err != nil {
		if ctx.Err() == nil {
			a.log.Warn("the scan arm could not open the liveness bucket; it opens it again next round",
				"bucket", topology.FanoutLivenessBucket, "holder", a.cfg.Holder, "error", err)
		}
		return nil
	}
	return liveness
}

func (a *Arm) contend(ctx context.Context, liveness jetstream.KeyValue) {
	if err := a.cfg.mayServe(ctx); err != nil {
		return
	}
	a.release(ctx)
	if len(a.Owned()) == int(a.cfg.Partitions) {
		return
	}
	live, ok := a.readLiveness(ctx, liveness)
	if !ok {
		return
	}
	for _, partition := range a.order() {
		if ctx.Err() != nil {
			break
		}
		if !a.free(live, partition) {
			continue
		}
		a.acquire(ctx, partition)
	}
}

// acquire runs partition's acquisition (startPartition) on a goroutine Run's cancellation waits
// for, unless one of partition's is under way already.
func (a *Arm) acquire(ctx context.Context, partition uint32) {
	a.mu.Lock()
	_, busy := a.acquiring[partition]
	if !busy {
		a.acquiring[partition] = a.cfg.clock().Now()
	}
	a.mu.Unlock()
	if busy {
		return
	}
	a.runs.Add(1)
	go func() {
		defer a.runs.Done()
		defer func() {
			a.mu.Lock()
			delete(a.acquiring, partition)
			a.mu.Unlock()
		}()
		a.startPartition(ctx, partition)
	}()
}

// startPartition leaves a canceled owner for Drain, but closes a stopped owner before making its
// slot eligible again. A damage hold must replace ownership under the same lock.
func (a *Arm) startPartition(ctx context.Context, partition uint32) {
	p, err := activate(ctx, a.conn, a.cfg, partition, false, true)
	if err != nil {
		if ctx.Err() == nil {
			a.failed(partition, err)
		}
		return
	}
	acquired := a.cfg.clock().Now()
	a.mu.Lock()
	a.owned[partition] = p
	a.mu.Unlock()
	a.runs.Add(1)
	go func() {
		defer a.runs.Done()
		err := p.Run(ctx)
		if ctx.Err() != nil {
			// The arm is stopping: the partition stays owned, for Drain.
			return
		}
		hold, damaged := store.HoldDamage(err, a.cfg.clock().Now(), a.cfg.Unreadable)
		if damaged {
			a.log.Warn("a partition's owner stopped at a broken lead; the replica contends for the partition again only once a read of the lead finds it ended",
				"partition", partition, "holder", a.cfg.Holder, "error", err)
		} else {
			a.log.Warn("a partition's owner stopped; the replica contends for the partition again",
				"partition", partition, "holder", a.cfg.Holder, "error", err)
		}
		p.Close()
		a.mu.Lock()
		delete(a.owned, partition)
		a.ended.add(p.Counts())
		a.retries.OwnerEnded(partition, acquired, a.cfg.clock().Now())
		if damaged {
			a.damaged[partition] = hold
		}
		a.mu.Unlock()
	}()
}

func (a *Arm) failed(partition uint32, err error) {
	if !errors.Is(err, store.ErrCopyFenceStored) {
		a.log.Info("the scan arm did not acquire a partition; it contends again next round",
			"partition", partition, "holder", a.cfg.Holder, "error", err)
		return
	}
	a.mu.Lock()
	attempted := a.acquiring[partition]
	next := a.retries.Failed(partition, attempted)
	a.mu.Unlock()
	a.log.Info("the scan arm did not acquire a partition once it had stored its copy fence; it contends for the partition again once its wait ends",
		"partition", partition, "holder", a.cfg.Holder, "attempted", attempted, "next", next, "error", err)
}

// release reads again the lead of each damaged partition whose read is due
// (store.DamageHold.Release), and lets the arm contend again for each partition whose broken lead
// has ended.
func (a *Arm) release(ctx context.Context) {
	a.mu.Lock()
	if len(a.damaged) == 0 {
		a.mu.Unlock()
		return
	}
	holds := maps.Clone(a.damaged)
	a.mu.Unlock()
	for partition, hold := range holds {
		released, err := hold.Release(ctx, a.conn, a.cfg.clock().Now())
		switch {
		case err != nil:
			a.log.Warn("the read of a damaged partition's lead failed; the replica reads it again later", "partition", partition, "holder", a.cfg.Holder, "error", err)
		case released:
			a.log.Info("a damaged partition's broken lead has ended; the replica contends for the partition again", "partition", partition, "holder", a.cfg.Holder)
			a.mu.Lock()
			delete(a.damaged, partition)
			a.mu.Unlock()
		}
	}
}

// readLiveness returns the round's candidate-selection snapshot. A missing value is not an
// absence proof; the acquisition checks liveness again before writing the owner key.
func (a *Arm) readLiveness(ctx context.Context, liveness jetstream.KeyValue) (map[uint32]string, bool) {
	type read struct {
		holder   string
		held, ok bool
	}
	reads := make([]read, a.cfg.Partitions)
	var readers sync.WaitGroup
	for p := range a.cfg.Partitions {
		readers.Add(1)
		go func() {
			defer readers.Done()
			get, cancel := a.cfg.clock().WithTimeout(ctx, store.LivenessRequestWait(a.cfg.LivenessEvery))
			defer cancel()
			entry, err := liveness.Get(get, store.LivenessKey(p))
			switch {
			case errors.Is(err, jetstream.ErrKeyNotFound):
				reads[p].ok = true
			case err != nil:
			default:
				value, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](entry.Value())
				reads[p] = read{holder: value.Holder, held: true, ok: err == nil}
			}
		}()
	}
	readers.Wait()
	live := map[uint32]string{}
	for p, r := range reads {
		if !r.ok {
			return nil, false
		}
		if r.held {
			live[uint32(p)] = r.holder
		}
	}
	a.mu.Lock()
	for p, holder := range live {
		if holder != a.cfg.Holder {
			a.retries.Reset(p)
		}
	}
	a.mu.Unlock()
	return live, true
}

// free excludes locally damaged partitions even after their liveness keys have aged out.
func (a *Arm) free(live map[uint32]string, partition uint32) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, mine := a.owned[partition]
	_, owned := live[partition]
	_, held := a.damaged[partition]
	return !mine && !owned && !held && a.retries.Due(partition, a.cfg.clock().Now())
}

// order is every partition, starting from one the holder's name chooses, so replicas that start
// together try different partitions first.
func (a *Arm) order() []uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(a.cfg.Holder))
	start := h.Sum32() % a.cfg.Partitions
	out := make([]uint32, a.cfg.Partitions)
	for i := range out {
		out[i] = (start + uint32(i)) % a.cfg.Partitions
	}
	return out
}

// Drain ends the arm's ownership of each partition it runs, after Run has returned: each owner
// commits a checkpoint through its last settled source, which acknowledges what that covers, and
// takes its liveness key out, so another replica acquires the partition at once rather than once
// the key ages out (Partition.Drain).
func (a *Arm) Drain(ctx context.Context) error {
	if a.running.Load() {
		return errors.New("scan: the arm drains only once Run has returned")
	}
	a.mu.Lock()
	owned := a.owned
	a.owned = map[uint32]*Partition{}
	a.mu.Unlock()
	var errs []error
	for _, partition := range slices.Sorted(func(yield func(uint32) bool) {
		for p := range owned {
			if !yield(p) {
				return
			}
		}
	}) {
		p := owned[partition]
		errs = append(errs, p.Drain(ctx))
		a.mu.Lock()
		a.ended.add(p.Counts())
		a.mu.Unlock()
	}
	return errors.Join(errs...)
}

// Release relinquishes every partition after Run returns, without committing held progress.
func (a *Arm) Release(ctx context.Context) error {
	if a.running.Load() {
		return errors.New("scan: the arm releases only once Run has returned")
	}
	a.mu.Lock()
	owned := maps.Clone(a.owned)
	a.mu.Unlock()
	for _, p := range owned {
		p.Close()
	}
	var errs []error
	for _, partition := range slices.Sorted(maps.Keys(owned)) {
		p := owned[partition]
		errs = append(errs, p.Release(ctx))
		a.mu.Lock()
		delete(a.owned, partition)
		a.ended.add(p.Counts())
		a.mu.Unlock()
	}
	return errors.Join(errs...)
}

// Close ends ownership without committing checkpoints or deleting liveness keys, after Run returns.
func (a *Arm) Close() {
	a.mu.Lock()
	owned := a.owned
	a.owned = map[uint32]*Partition{}
	a.mu.Unlock()
	for _, p := range owned {
		p.Close()
	}
	for _, p := range owned {
		<-p.halted
		p.release()
		p.owner.Release()
		a.mu.Lock()
		a.ended.add(p.Counts())
		a.mu.Unlock()
	}
}
