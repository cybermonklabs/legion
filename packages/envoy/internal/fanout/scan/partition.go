package scan

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Partition is one partition's owner as the scan arm runs it: the store's owner of the partition,
// its copy writer, the protocol core it decides sources with, its durable, its readers of
// envoy_presence and envoy_session_positions and, for partition 0, the authority writer. Its steps
// (CopyStep, CommitStep, Pass, Run) run on one goroutine at a time, the core's.
type Partition struct {
	cfg       Config
	partition uint32
	log       *slog.Logger
	clock     clock.Clock
	js        jetstream.JetStream
	// client makes the leader-answered reads of single subjects on the same connection
	// (bus.Client.NextBySubject).
	client *bus.Client
	// heads is the head-record adapter, reading envoy_context_records through client, of the epoch
	// readHeads read last.
	heads            *store.HeadRecords
	bucketRestore    uint64
	bucketReconnects uint64
	bucketViolation  error
	bucketHeld       bool

	owner     *store.Owner
	cw        *store.CopyWriter
	core      *protocol.Partition
	durable   jetstream.Consumer
	presence  *store.PresenceReader
	positions *store.PositionReader
	// recorded are the readers' positions the recovered checkpoint names, where Start resets them;
	// presenceAt is the presence reader's position that the core's state holds, recorded's until
	// the reader first applies what it read; weighed is the positions reader's last weighed write
	// as of the last commit.
	recorded   readerPositions
	presenceAt store.ReaderPosition
	weighed    uint64
	authority  *store.AuthorityWriter
	// identity is ENVOY_NOTIFICATIONS' identity as the recovery read it, every source's StreamID.
	identity string
	// control is ENVOY_CONTROL's identity as the owner read it at its activation or after its last
	// writer hold (readControl), which the core takes with each source.
	control string
	// restore is the last restore whose boundary the partition's rebuild passed, which each
	// checkpoint names; zero before any.
	restore listenerwire.RecoveryLink

	// halt ends running: the owner's intervals and the readers, which runs counts; halted is
	// closed once they have ended.
	running  context.Context
	halt     context.CancelFunc
	runs     sync.WaitGroup
	halted   chan struct{}
	haltOnce sync.Once
	boundary struct {
		sync.Mutex
		rebuild *store.Rebuilding
		closed  bool
	}

	// incoming are the sources taken from deliveries, or read from the stream where a delivery
	// skipped them, in stream order, that the core has not decided yet; seen is the last sequence
	// among them or decided, or that a read of skipped sources decided.
	incoming []protocol.Source
	seen     uint64
	// behind are the delivered sources past the next one the partition has not taken whose skipped
	// sources a read has not decided yet, in stream order, and readAt when the owner reads them
	// again (takeBehind).
	behind []protocol.Source
	readAt time.Time
	// deliveries are the durable's deliveries since the last CommitStep, each held by the owner
	// there until a committed checkpoint covers it.
	deliveries []delivery
	// held is the source the core holds for a read, nil with none.
	held *heldSource
	// queue are the decided sources from the first unsettled one on, in stream order; settled is
	// the last source every write of which, and of each source before it, is stored.
	queue   []*owed
	settled uint64
	// window are the sequences of the sources the owner took past its committed checkpoint, in
	// stream order: each it decided, settled or not, or holds for a read, until a checkpoint it
	// commits passes it. lowSettledAt is when Run or Turn found the first of them settled, zero
	// until then (noteSettled).
	window       []uint64
	lowSettledAt time.Time
	// aboveCheckpoint is len(window), and the most it held in the current timed window.
	aboveCheckpoint WindowMax
	// retryAt is the earliest an unsettled source's writes are stored again.
	retryAt time.Time
	// controlHeld is whether partition 0 holds a control write it could not store, the write of an
	// authority pass, and controlAfter the last source decided when the write was refused: no
	// source past it is copied until a pass stores.
	controlHeld  bool
	controlAfter uint64
	nextPass     time.Time
	// passing answers the error of partition 0's pass under way that the run ended before, nil with
	// none (runPass).
	passing <-chan error
	// committed is whether a CommitStep of this activation has committed; checkpoint is the last
	// checkpoint it committed, and accepted that checkpoint's source sequence; saved is the state
	// keys of envoy_fanout as the owner last read or committed them.
	committed  bool
	checkpoint listenerwire.FanoutCheckpoint
	accepted   uint64
	saved      saved
	// rebuilding is whether the copy writer's rebuild is handing the partition its sources; rec is
	// the recovery it rebuilds from and rebuild its steps, both nil once it has ended.
	rebuilding         bool
	closeRebuild       bool
	rec                *store.Recovery
	rebuild            *store.Rebuilding
	storedOpen         *listenerwire.FanoutOpenRebuild
	contextReplays     []store.ContextReplay
	contextReplayReady bool

	coveredIdentity      string
	covered              uint64
	rebuildFloorIdentity string
	rebuildFloor         uint64
	// kept is what a commit names while a rebuild in place runs (RecoverAfterHold), nil outside
	// one: the source the owner had reached when it recovered in place and its state as of that
	// source, under the identities before the restore. The checkpoint moves to that source, as the
	// delivery-promise model's commitStep during a rebuild sets it to the process's own position, and
	// an owner that recovers the partition before the rebuild ends still owes the restore's rebuild,
	// which covers that source. Progress is bounded separately by the source settled when the
	// restore was accepted, so a later restore cannot skip copies that were still queued then.
	kept *keptCheckpoint
	// pendingInPlace is a recovery in place whose restore the copy writer has accepted and whose
	// rebuild has not started, nil outside one (resumeInPlace): until it starts, the owner decides
	// and commits nothing, and every call that recovers takes it up again, never accepting the
	// restore a second time.
	pendingInPlace *inPlace
	// restoredDisk is the partition's context, authority and wake keys of envoy_fanout as a read
	// witnessed after the owner's last recovery in place found them (readRestoredDisk), which the
	// owner's next commit makes what its state holds (reconcile), nil outside one: a restore can
	// take a key away, or put an older one back, under a checkpoint whose state still names it.
	restoredDisk map[string][]byte
	// routed is whether the router hands the owner its sources (ActivateRouted), and started whether
	// Start has opened what the owner's steps read and committed its first checkpoint.
	routed, started bool
	// retirements are the retirement requests the core owed that the owner has not stored yet.
	retirements []protocol.Write
	// cleaning is whether the term's first copy is stored, which starts the owner's delete of the
	// mailbox-fence version its takeover replaced (store.Owner.CleanUpFence).
	cleaning bool
	// owedRead is the owner's published owed read (LastOwedRead), nil before its first read, and
	// owedAt when it reads again (readOwedIfDue).
	owedRead atomic.Pointer[OwedRead]
	owedAt   time.Time
	holds    map[string]*sessionHold
	pending  map[string]*pendingView
	writers  map[protocol.ContextKey]*writerRecord

	heldView    atomic.Pointer[[]HeldSession]
	heldScratch []HeldSession
	heldTimes   map[string]heldTime

	retires   chan retireCall
	retireSub *nats.Subscription
	wakes     map[string]listenerwire.FanoutWake
	wakeAt    time.Time

	stored               atomic.Uint64
	refusedSenderNotices atomic.Uint64
	// maxUnsettled is the most decided sources the owner held unsettled at once (unsettled),
	// maxAboveCheckpoint the most it held above its committed checkpoint (window), and maxCommitLag
	// the longest it held a full window after lowSettledAt, until a commit passed that source.
	maxUnsettled       atomic.Int64
	maxAboveCheckpoint atomic.Int64
	maxCommitLag       atomic.Int64
}

// delivery is one delivery of the partition's durable: its source's sequence and how it is
// acknowledged or handed back.
type delivery struct {
	seq      uint64
	delivery store.Delivery
}

// keptCheckpoint is a checkpoint and the state as of it, through, under the source identity source
// and the mailbox identity mailboxes, the identity the owner's copies were written under: the
// checkpoint committed last can name an older one, under which none of the copies since are stored.
// Its decided-source position through can exceed storedThrough, the bound on recorded progress.
type keptCheckpoint struct {
	through uint64
	// Recorded progress must not skip a source whose copies this mailbox identity never stored.
	storedThrough     uint64
	state             snapshot
	source, mailboxes string
	covered           *uint64
}

// inPlace is a recovery in place as its copy writer accepted it (store.Recovery), with what the
// owner had then: the checkpoint its commits name until the rebuild ends (keptCheckpoint), which
// holds the source it had reached and its coverage then; waiting, the sources it had taken and not
// decided, the held one first; and offered, how many of them the router had handed it, so a source
// handed later waits behind them. reset is whether the owner has started its core again from the
// recovery, after which a later call takes up only the rebuild's start. The accepted recovery and
// kept checkpoint survive retries, so a failed repair read cannot replace the stored-source bound
// with a later rebuild position.
type inPlace struct {
	rec     *store.Recovery
	kept    *keptCheckpoint
	waiting []protocol.Source
	offered int
	reset   bool
}

// snapshot is a state of the core and the presence reader's position the state holds, which a
// checkpoint that carries the state names (Partition.presenceAt).
type snapshot struct {
	state    protocol.State
	presence store.ReaderPosition
}

// readerPositions are the positions of the presence and positions readers a checkpoint names.
type readerPositions struct {
	presence, positions store.ReaderPosition
}

// heldSource is the source the core holds for a read, the state before the core took it where it
// may change it, and the backfill executor of a registration's transfer; or a source the core has
// not taken (head): a head awaiting its registration's witness or confirmation write, or a source
// on a writer's lane whose header block could not be read again yet.
type heldSource struct {
	src      protocol.Source
	before   *snapshot
	backfill *store.Backfill
	head     bool
}

// owed is a decided source and the copies and markers it owes, in order: stored of them are
// stored. before is the core's state before it decided the source, kept where the source may have
// changed it, which is the state as of the source before it; refusal is why its last store failed.
// wakes are the wakes it owes once its copies are stored.
type owed struct {
	src      protocol.Source
	writes   []protocol.Write
	markers  []store.Marker
	end      *endEntry
	stored   int
	backfill *store.Backfill
	before   *snapshot
	refusal  error
	retained uint64
	wakes    []protocol.Write

	writer      listenerwire.FanoutWriterKind
	writerStart protocol.Position
}

func (o *owed) settled() bool {
	return (o.end == nil || o.end.ready) && o.stored == len(o.writes)+len(o.markers)
}

// Activate acquires partition of cfg on conn, a connection as fan-out's storage user, and
// recovers it, and returns its owner's arm ready for its first source: it takes every step of an
// acquisition in order (Contend, Acquisition.TakeOwnerKey, Acquisition.InstallCopyFence,
// Acquisition.InstallMailboxFence, Acquisition.InstallControlFence, Acquisition.Activate),
// Partition.Start, and each step of the rebuild (Partition.RebuildStep), committing as Run does
// meanwhile, and commits once more after the rebuild's end.
func Activate(ctx context.Context, conn *nats.Conn, cfg Config, partition uint32) (*Partition, error) {
	return activate(ctx, conn, cfg, partition, false, false)
}

// activate is Activate, or, where routed, ActivateRouted: an owner that opens no durable and whose
// presence and positions readers are fed; ifFree, it checks the partition's liveness key again
// with its first reads (Acquisition.CheckLiveness), as the arm's acquisition does.
func activate(ctx context.Context, conn *nats.Conn, cfg Config, partition uint32, routed, ifFree bool) (*Partition, error) {
	a, err := contend(ctx, conn, cfg, partition, routed)
	if err != nil {
		return nil, err
	}
	if ifFree {
		a.CheckLiveness()
	}
	p, err := a.activate(ctx)
	if err != nil {
		a.Close()
		return nil, err
	}
	return p, nil
}

// Acquisition is one partition's acquisition by an owner of this arm, in the store's ordered steps
// (store.Contender): TakeOwnerKey, then InstallCopyFence, InstallMailboxFence and, for partition 0,
// InstallControlFence, then Activate, which makes the partition's owner. A step that fails leaves
// the earlier ones as they stand; Close ends an acquisition that made no owner.
type Acquisition struct {
	p         *Partition
	contender *store.Contender
	// ifFree has the first step check the partition's liveness key again (CheckLiveness).
	ifFree bool
}

// Contend begins an acquisition of partition of cfg on conn, a connection as fan-out's storage
// user: it makes the store's contender. It writes nothing.
func Contend(ctx context.Context, conn *nats.Conn, cfg Config, partition uint32) (*Acquisition, error) {
	return contend(ctx, conn, cfg, partition, false)
}

// contend is Contend, or, where routed, ContendRouted.
func contend(ctx context.Context, conn *nats.Conn, cfg Config, partition uint32, routed bool) (*Acquisition, error) {
	if err := cfg.check(); err != nil {
		return nil, err
	}
	if partition >= cfg.Partitions {
		return nil, fmt.Errorf("scan: partition %d is no partition of %d", partition, cfg.Partitions)
	}
	cfg = cfg.withShared()
	js, err := jetstream.New(conn)
	if err != nil {
		return nil, fmt.Errorf("scan: open JetStream: %w", err)
	}
	running, halt := context.WithCancel(context.Background())
	p := &Partition{
		cfg: cfg, partition: partition, log: cfg.logger().With("partition", partition, "holder", cfg.Holder),
		clock: cfg.clock(), js: js, client: store.StorageClient(conn), routed: routed,
		running: running, halt: halt, halted: make(chan struct{}), holds: map[string]*sessionHold{}, pending: map[string]*pendingView{},
		writers: map[protocol.ContextKey]*writerRecord{},
		retires: make(chan retireCall),
	}
	go func() {
		<-running.Done()
		p.runs.Wait()
		close(p.halted)
	}()
	contender, err := store.NewContender(ctx, conn, store.Config{
		Partition: partition, Partitions: cfg.Partitions, Holder: cfg.Holder,
		CheckpointEvery: cfg.CheckpointEvery, LivenessEvery: cfg.LivenessEvery, FenceRefreshEvery: cfg.FenceRefreshEvery,
		RetirementResendEvery: cfg.RetirementResendEvery,
		Clock:                 cfg.Clock, Logger: cfg.Logger, ClockSkew: cfg.ClockSkew, ValidationClaims: cfg.ValidationClaims,
		Pinned: cfg.Pinned, Unreadable: cfg.Unreadable, AfterOwnerKey: cfg.AfterOwnerKey,
		Serving: cfg.Serving,
	})
	if err != nil {
		p.Close()
		return nil, err
	}
	return &Acquisition{p: p, contender: contender}, nil
}

// activate takes the acquisition's every step, then Start, then the rebuild's steps with the
// owner's commits between them (FinishRebuild).
func (a *Acquisition) activate(ctx context.Context) (*Partition, error) {
	for _, step := range []func(context.Context) error{a.TakeOwnerKey, a.InstallCopyFence, a.InstallMailboxFence, a.InstallControlFence} {
		if err := step(ctx); err != nil {
			return nil, err
		}
	}
	p, err := a.Activate(ctx)
	if err != nil {
		return nil, err
	}
	if err := p.Start(ctx); err != nil {
		return nil, err
	}
	if err := p.FinishRebuild(ctx); err != nil {
		return nil, err
	}
	return p, nil
}

// FinishRebuild takes each remaining step of the owner's rebuild (RebuildStep), each step whose
// read decides nothing again each retry interval, with the owner's commits between them, once each
// checkpoint interval and wherever its window is full, as Run commits; then it commits through the
// rebuild's end. It runs once Start has started the owner, so the checkpoint keeps within the
// window of the sources the rebuild decides however long its boundary waits.
func (p *Partition) FinishRebuild(ctx context.Context) error {
	if err := p.rebuildCommitting(ctx); err != nil {
		return err
	}
	return p.CommitStep(ctx)
}

func (p *Partition) rebuildCommitting(ctx context.Context) error {
	commitAt := p.clock.Now().Add(p.checkpointEvery())
	for p.rebuild != nil {
		_, stepErr := p.RebuildStep(ctx)
		if stepErr != nil && !errors.Is(stepErr, store.ErrUndecided) {
			return stepErr
		}
		if now := p.clock.Now(); !now.Before(commitAt) || p.commitDue() {
			commitAt = now.Add(p.checkpointEvery())
			if err := p.CommitStep(ctx); err != nil {
				if stop := p.stopped(ctx); stop != nil {
					return stop
				}
				p.log.Warn("the owner could not commit its checkpoint during its rebuild; it commits at its next interval or full window", "error", err)
			}
		}
		if stepErr != nil {
			if err := p.undecided(ctx, "the rebuild's read", stepErr); err != nil {
				return err
			}
		}
	}
	return nil
}

// Term is the term the acquisition took at its first step; 0 before.
func (a *Acquisition) Term() uint64 { return a.contender.Term() }

// TakeOwnerKey is the acquisition's first step (store.Contender.TakeOwnerKey, or
// store.Contender.TakeOwnerKeyIfFree after CheckLiveness).
func (a *Acquisition) TakeOwnerKey(ctx context.Context) error {
	if a.ifFree {
		return a.contender.TakeOwnerKeyIfFree(ctx)
	}
	return a.contender.TakeOwnerKey(ctx)
}

// CheckLiveness has the acquisition's first step read the partition's liveness key again, with
// the key's index, together with its first reads, and write nothing while a live owner holds the
// partition (store.Contender.TakeOwnerKeyIfFree): what an arm's acquisition does once its read of
// the key answered not found, which a deleted key, one gone with its age and a stored one a read
// did not load all answer.
func (a *Acquisition) CheckLiveness() { a.ifFree = true }

// InstallCopyFence installs this term's copy fence (store.Contender.InstallCopyFence).
func (a *Acquisition) InstallCopyFence(ctx context.Context) error {
	return a.contender.InstallCopyFence(ctx)
}

// InstallMailboxFence installs this term's mailbox fence (store.Contender.InstallMailboxFence).
func (a *Acquisition) InstallMailboxFence(ctx context.Context) error {
	return a.contender.InstallMailboxFence(ctx)
}

// InstallControlFence installs this term's control fence, partition 0's alone
// (store.Contender.InstallControlFence).
func (a *Acquisition) InstallControlFence(ctx context.Context) error {
	return a.contender.InstallControlFence(ctx)
}

// Close ends an acquisition that made no owner, or the owner it made (Partition.Close).
func (a *Acquisition) Close() { a.contender.Close(); a.p.Close() }

// Activate is the acquisition's last step: it writes the owner key (store.Contender.Activate),
// active, or in the phase damaged its takeover found the key in, and keeps the owner's intervals
// from then on; holds a damaged partition, storing nothing, until the damage ends and the owner
// writes the key active (store.Owner.HoldDamaged); opens the copy writer, reads the epoch of the
// bucket's source (readHeads), reads recovery from the checkpoint witnessed after the owner-key
// CAS, decodes the joined state (readState); reads every head key of the partition
// (store.Owner.ReadStartHeads) after a restore of envoy_context_records whose epoch no head of that
// state names, and after a restart with no checkpoint or one below ENVOY_NOTIFICATIONS' first
// sequence (store.Recovery.BelowFirst), and waits until each value it read has landed in
// ENVOY_NOTIFICATIONS (store.StartHeads.Landed), its checkpoint holding the wait's start, kept from
// an earlier owner's, while envoy_fanout_landing_wait_seconds{wait="start"} counts from it; after
// such a restart then sets each context's state at the first retained source
// (store.HeadRecords.StartState), keeping its absence clock, and drops the state of a context no
// registration had spoken for there, while after a restore of the bucket it keeps its own state;
// makes the core and, for partition 0, the authority writer, which takes from that state's
// authority only the keys whose last records it proves at its first pass (store.AuthorityWriter),
// and takes over its lead before the partition's first decision (store.AuthorityWriter.TakeOver);
// stores the rebuild the recovery decided in the partition's checkpoint
// (store.CopyWriter.StoreOpenRebuild) unless that checkpoint holds it already; and starts the
// rebuild through the owner (store.CopyWriter.StartRebuild), which stores the gap markers the
// recovery owes. A read that decides nothing (store.ErrUndecided) is made again each retry
// interval, while the owner's liveness holds the partition. It answers the partition's owner, whose
// rebuild RebuildStep goes on with.
func (a *Acquisition) Activate(ctx context.Context) (*Partition, error) {
	p := a.p
	if p.running.Err() != nil {
		return nil, errors.New("scan: the acquisition was closed")
	}
	owner, err := a.contender.Activate(ctx)
	if err != nil {
		return nil, err
	}
	p.owner = owner
	// The owner's intervals start at once, so its liveness holds the partition while the damage
	// holds it and while it recovers, however long the rebuild takes. Its checkpoint ticks find no
	// pending progress: only CommitStep advances it, and commits at once.
	p.runs.Add(1)
	go func() {
		defer p.runs.Done()
		if err := owner.Run(p.running); err != nil && p.running.Err() == nil {
			p.log.Warn("the partition's owner stopped", "term", owner.Term(), "error", err)
		}
	}()
	if err := owner.HoldDamaged(ctx); err != nil {
		return nil, err
	}
	if p.cw, err = owner.CopyWriter(ctx, store.WriterConfig{ContextCap: p.cfg.ContextCap, TTL: p.cfg.TTL, Records: p.cfg.Records}); err != nil {
		return nil, err
	}
	if err := p.readHeads(ctx); err != nil {
		return nil, err
	}
	var rec *store.Recovery
	var state protocol.State
	var kept saved
	for {
		if rec, err = p.cw.Recover(ctx); err == nil {
			if state, kept, err = p.readState(ctx, rec); err == nil {
				break
			}
		}
		if err = p.undecided(ctx, "the takeover's read of its checkpoint and state", err); err != nil {
			return nil, err
		}
	}
	p.identity = rec.Chain.Identity
	for {
		if err = p.readControl(ctx); err == nil {
			break
		}
		if err = p.undecided(ctx, "the takeover's read of "+topology.ControlStream+"'s identity", err); err != nil {
			return nil, err
		}
	}
	if err := p.startHeads(ctx, rec, &state); err != nil {
		return nil, err
	}
	p.saved = kept
	state.Applied = rec.After
	if p.core, err = protocol.New(protocol.Config{
		Partition: p.partition, Partitions: p.cfg.Partitions, AgentInputAfter: p.cfg.AgentInputAfter,
		Recovery: rec.Chain, ScopePermits: p.cfg.ScopePermits,
		FreshnessWindow: p.cfg.FreshnessWindow, SourceCheck: p.cfg.SourceCheck, PublisherSourceAllowed: p.cfg.PublisherSourceAllowed,
		AbsenceLimit: p.cfg.AbsenceLimit, WakeAfter: p.cfg.WakeAfter,
	}, state); err != nil {
		return nil, err
	}
	if err := p.quarantineHydration(); err != nil {
		return nil, err
	}
	p.seen, p.settled = rec.After.Seq, rec.After.Seq
	if rec.Checkpoint != nil && rec.Checkpoint.RecoveryID != "" && rec.Checkpoint.RestoredThrough != nil {
		p.restore = listenerwire.RecoveryLink{RecoveryID: rec.Checkpoint.RecoveryID, RestoredThrough: *rec.Checkpoint.RestoredThrough}
	}
	if c := rec.Checkpoint; c != nil {
		if c.PresenceSeq != nil {
			p.recorded.presence = store.ReaderPosition{StreamID: c.PresenceStreamID, Seq: *c.PresenceSeq}
		}
		if c.PositionsSeq != nil {
			p.recorded.positions = store.ReaderPosition{StreamID: c.PositionsStreamID, Seq: *c.PositionsSeq}
		}
	}
	p.presenceAt = p.recorded.presence
	if p.partition == 0 {
		authority := p.cfg.Authority
		authority.Stored = state.Authority
		authority.Partitions = p.cfg.Partitions
		if p.authority, err = owner.AuthorityWriter(authority); err != nil {
			return nil, err
		}
		for {
			if err = p.authority.TakeOver(ctx); err == nil {
				break
			}
			if err = p.undecided(ctx, "the takeover of partition 0's lead", err); err != nil {
				return nil, err
			}
		}
	}
	rederiveThrough := rec.After.Seq
	if checkpoint := rec.Checkpoint; checkpoint != nil {
		if mapped, ok := rec.Chain.Map(checkpoint.SourceStreamID, checkpoint.SourceSeq); ok {
			rederiveThrough = max(rederiveThrough, mapped)
		}
	}
	for {
		if err = p.rederive(ctx, rederiveThrough); err == nil {
			break
		}
		if err = p.undecided(ctx, "the activation's resolution of its held heads", err); err != nil {
			return nil, err
		}
	}
	p.rec, p.rebuilding = rec, true
	if err := p.seedCoverage(ctx, rec.Checkpoint); err != nil {
		return nil, err
	}
	p.startRebuildFloor(rec.Checkpoint)
	p.prepareContextReplays(rec)
	if err := p.storeOpenRebuild(ctx, rec); err != nil {
		return nil, err
	}
	if p.rebuild, err = p.cw.StartRebuild(ctx, rec, p); err != nil {
		return nil, err
	}
	p.watchBoundary(p.rebuild)
	return p, nil
}

func (p *Partition) storeOpenRebuild(ctx context.Context, rec *store.Recovery) error {
	open := rec.OpenRebuild()
	if open == nil || rec.Checkpoint != nil && rec.Checkpoint.OpenRebuild == open {
		p.storedOpen = open
		return nil
	}
	checkpoint, err := p.recoveredCheckpoint(ctx, rec)
	if err != nil {
		return err
	}
	checkpoint.OpenRebuild = open
	if err := p.cw.StoreOpenRebuild(ctx, checkpoint); err != nil {
		return err
	}
	p.storedOpen = open
	return nil
}

func (p *Partition) recoveredCheckpoint(ctx context.Context, rec *store.Recovery) (listenerwire.FanoutCheckpoint, error) {
	var checkpoint listenerwire.FanoutCheckpoint
	if rec.Checkpoint != nil {
		checkpoint = *rec.Checkpoint
		checkpoint.StartWaitSince = time.Time{}
	} else {
		mailboxes, err := p.cw.MailboxStreamID(ctx)
		if err != nil {
			return listenerwire.FanoutCheckpoint{}, err
		}
		checkpoint = listenerwire.FanoutCheckpoint{SourceStreamID: rec.After.StreamID, SourceSeq: rec.After.Seq, MailboxStreamID: mailboxes}
	}
	checkpoint.Partitions = new(uint64(p.cfg.Partitions))
	return checkpoint, nil
}

func (p *Partition) startHeads(ctx context.Context, rec *store.Recovery, state *protocol.State) error {
	var newest uint64
	for _, st := range state.Contexts {
		newest = max(newest, st.Epoch)
	}
	below := rec.BelowFirst()
	if !below && p.bucketRestore <= newest {
		return nil
	}
	var heads *store.StartHeads
	for {
		var err error
		if heads, err = p.owner.ReadStartHeads(ctx, p.cfg.Partitions); err == nil {
			break
		}
		if err = p.undecided(ctx, "the start's read of every head key", err); err != nil {
			return err
		}
	}
	if err := p.awaitStartLanding(ctx, rec, heads); err != nil || !below {
		return err
	}
	listed := map[protocol.ContextKey]bool{}
	for _, key := range heads.Keys {
		ck := protocol.ContextKey{Session: key.Session, Context: key.Context}
		if h := p.holds[key.Session]; h != nil {
			if _, pinned := h.marks[key.Context]; pinned {
				continue
			}
		}
		for {
			st, ok, err := p.heads.StartState(ctx, p.client, rec.Chain.Identity, key, rec.After.Seq)
			if err == nil {
				if !ok {
					break
				}
				st.Absence = state.Contexts[ck].Absence
				state.Contexts[ck] = st
				listed[ck] = true
				break
			}
			if err = p.undecided(ctx, "the start's state of "+key.Session+"/"+key.Context+" at the first retained source", err); err != nil {
				return err
			}
		}
	}
	for ck, st := range state.Contexts {
		if !listed[ck] {
			st.LivePending = true
			state.Contexts[ck] = st
		}
	}
	return nil
}

func (p *Partition) awaitStartLanding(ctx context.Context, rec *store.Recovery, heads *store.StartHeads) error {
	since := p.clock.Now()
	if rec != nil && rec.Checkpoint != nil && !rec.Checkpoint.StartWaitSince.IsZero() {
		since = rec.Checkpoint.StartWaitSince
	}
	partition := strconv.FormatUint(uint64(p.partition), 10)
	waiting := false
	for {
		err := heads.Landed(ctx)
		if err == nil {
			break
		}
		if !errors.Is(err, store.ErrUndecided) {
			return err
		}
		if !waiting {
			p.log.Warn("the owner copies nothing until each head value it read has landed", "since", since, "error", err)
			if rec != nil {
				if err := p.storeStartWait(ctx, rec, since); err != nil {
					return err
				}
			}
			waiting = true
		}
		p.cfg.LandingWait.Set(p.clock.Now().Sub(since).Seconds(), partition, LandingWaitStart)
		if err := p.clock.Sleep(ctx, p.retryEvery()); err != nil {
			return err
		}
	}
	p.cfg.LandingWait.Set(0, partition, LandingWaitStart)
	if !waiting || rec == nil {
		return nil
	}
	return p.storeStartWait(ctx, rec, time.Time{})
}

func (p *Partition) storeStartWait(ctx context.Context, rec *store.Recovery, since time.Time) error {
	checkpoint, err := p.recoveredCheckpoint(ctx, rec)
	if err != nil {
		return err
	}
	checkpoint.StartWaitSince = since
	return p.cw.StoreOpenRebuild(ctx, checkpoint)
}

// StoreBoundary stores the rebuild's open rebuild with its boundary in the partition's checkpoint
// (store.RebuildArm) where the checkpoint does not hold it yet: by a commit, or, before Start or at
// an activation whose owner has settled no source past the rebuild's start and so commits nothing
// yet, by the checkpoint the activation recovered, carrying it (store.CopyWriter.StoreOpenRebuild).
// An owner commits nothing before Start, which opens the readers whose positions a commit names, so
// a caller that takes the rebuild's steps before Start stores the boundary that way.
func (p *Partition) StoreBoundary(ctx context.Context) error {
	if p.storedOpen != nil && p.storedOpen.Through != nil {
		return nil
	}
	if p.started {
		if err := p.commitProgress(ctx); err != nil {
			return err
		}
		if p.storedOpen != nil && p.storedOpen.Through != nil {
			return nil
		}
	}
	return p.storeOpenRebuild(ctx, p.rec)
}

// undecided answers err, the error of what, unless it is a read that decides nothing
// (store.ErrUndecided): then it reports it and waits a retry interval, for the caller to read
// again, and answers nil, or the owner's stop, or ctx's error once ctx ends.
func (p *Partition) undecided(ctx context.Context, what string, err error) error {
	if !errors.Is(err, store.ErrUndecided) {
		return err
	}
	if p.owner != nil {
		if stop := p.owner.Err(); stop != nil {
			return stop
		}
	}
	p.log.Warn("a read decides nothing yet; the owner reads again", "what", what, "error", err)
	return p.clock.Sleep(ctx, p.retryEvery())
}

// RebuildStep takes the rebuild's next step (store.Rebuilding.Step): it hands the owner the next
// source of the rebuild, or, past the recovery's boundary, stores its rebuild_complete markers.
// It reports whether the rebuild has ended, after which the owner's next source is the first past
// the boundary: at its activation Start opens what its later steps read, and after a recovery in
// place (RecoverAfterHold) its steps go on.
func (p *Partition) RebuildStep(ctx context.Context) (bool, error) {
	if p.rebuild == nil {
		return false, errors.New("scan: the owner runs no rebuild")
	}
	if err := p.replayContexts(ctx); err != nil {
		return false, err
	}
	done, err := p.rebuild.Step(ctx)
	if err != nil || !done {
		return false, err
	}
	rec := p.rec
	p.rebuild, p.rec, p.rebuilding, p.kept = nil, nil, false, nil
	p.watchBoundary(nil)
	p.seen, p.settled = max(p.seen, rec.Through), max(p.settled, rec.Through)
	if n := len(p.incoming); n > 0 {
		p.seen = max(p.seen, p.incoming[n-1].Seq)
	}
	if n := len(rec.Restores); n > 0 {
		p.restore = rec.Restores[n-1]
	}
	p.releaseContextCopies()
	return true, nil
}

// AwaitRebuildBoundary fixes the native boundary before later sources arrive without consuming
// rebuild progress. The caller owns the partition's steps and must not run it beside Run or Turn.
func (p *Partition) AwaitRebuildBoundary(ctx context.Context) error {
	if p.rebuild == nil {
		return errors.New("scan: the owner runs no rebuild")
	}
	return p.rebuild.AwaitBoundary(ctx)
}

// RecoverAfterHold reads the chains of recovery records again where a writer hold may have come
// since the copy writer last read them (store.CopyWriter.Restored). Where they hold a restore since,
// the owner reads the epoch of the bucket's source again (readHeads) and recovers in place under
// its own term, as a live owner after a writer hold does: its
// copy writer checks that both fences still name its term, which stops it otherwise, and reads the
// recovery whose rebuild ends at ENVOY_NOTIFICATIONS' last sequence once the bucket's values have
// landed (store.CopyWriter.RecoverInPlace); the owner reads the partition's context, authority and
// wake keys of envoy_fanout at a fresh witness (resumeInPlace), keeps the checkpoint its commits
// name until the rebuild ends (kept), and commits it with the rebuild the recovery decided, before
// the rebuild's first marker; the owner's core starts again after the rebuild's start, as at an
// activation, its unsettled sources are decided again by the rebuild, and the sources it took past
// the boundary that the restored stream still holds wait for their turn after it, as those it keeps
// behind a gap wait behind it (survivors); where ENVOY_NOTIFICATIONS has a new identity, partition
// 0's authority writer begins a new term of its chains (store.AuthorityWriter.Forget); and the
// rebuild starts, storing the gap markers the recovery owes (store.CopyWriter.StartRebuild). It
// reports whether it began a rebuild, which RebuildStep goes on with; CopyStep and Turn decide no
// source until it has ended. Where the chains hold no restore since, the owner reads the epoch of
// the bucket's source again after each writer hold (store.HoldMarks); where the bucket's latest
// restore is newer than the one it last read, writers resumed after a restore of the bucket, and it
// reads every head key of its partition (store.Owner.ReadStartHeads) and copies nothing until each
// value it read has landed, envoy_fanout_landing_wait_seconds{wait="start"} counting from the
// wait's start, before it takes its next source; it keeps its own state, whose later head records
// each take effect at their own position. A recovery accepted before a failed repair read is
// resumed before any new check for a restore. Until the full read ends, its read failures answer
// as repairReadFailed says, and no source is decided or checkpoint committed.
func (p *Partition) RecoverAfterHold(ctx context.Context) (bool, error) {
	if !p.started {
		return false, errNotStarted
	}
	if p.pendingInPlace != nil {
		if err := p.resumeInPlace(ctx); err != nil {
			return false, err
		}
		return true, nil
	}
	if p.rebuild != nil {
		return false, nil
	}
	restored, err := p.readAfterHold(ctx)
	if err != nil || !restored {
		return false, err
	}
	if err := p.recoverInPlace(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// readAfterHold is RecoverAfterHold's reads before it takes anything: ENVOY_CONTROL's identity
// (readControl), the copy writer's chains of recovery records with ENVOY_MAILBOXES' identity, where
// a writer hold may have come since it last read them (store.CopyWriter.Restored), and, where they
// hold a restore since, the epoch of the bucket's source (readHeads). It reports whether they hold
// such a restore. Each read keeps its answer alone, and only once it has one, so after a read that
// fails the next call makes them all again from the first.
func (p *Partition) readAfterHold(ctx context.Context) (bool, error) {
	if err := p.readControl(ctx); err != nil {
		return false, err
	}
	restored, err := p.cw.Restored(ctx)
	if err != nil {
		return false, err
	}
	if !restored {
		return false, p.readBucketAfterHold(ctx)
	}
	if err := p.readHeads(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func (p *Partition) readBucketAfterHold(ctx context.Context) error {
	if reconnects, violation := store.HoldMarks(p.client.Conn); !p.bucketHeld && reconnects == p.bucketReconnects && violation == p.bucketViolation {
		return nil
	}
	restore := p.bucketRestore
	if err := p.readHeads(ctx); err != nil {
		return err
	}
	p.bucketHeld = p.bucketHeld || p.bucketRestore > restore
	if !p.bucketHeld {
		return nil
	}
	var heads *store.StartHeads
	for {
		var err error
		if heads, err = p.owner.ReadStartHeads(ctx, p.cfg.Partitions); err == nil {
			break
		}
		if err = p.undecided(ctx, "the read of every head key after a restore of "+store.ContextRecordsStream, err); err != nil {
			return err
		}
	}
	if err := p.awaitStartLanding(ctx, nil, heads); err != nil {
		return err
	}
	p.bucketHeld = false
	return nil
}

// recoverInPlace is RecoverAfterHold's recovery in place from the restore its reads found
// (readAfterHold): the copy writer's RecoverInPlace, then what the owner has as of it, kept for the
// rebuild's start (inPlace), which resumeInPlace takes from there.
func (p *Partition) recoverInPlace(ctx context.Context) error {
	reached := p.settled
	storedThrough := p.settled
	switch {
	case p.held != nil:
		reached = p.held.src.Seq - 1
	case len(p.queue) > 0:
		reached = max(reached, p.queue[len(p.queue)-1].src.Seq)
	}
	covered := p.coverage(p.coveredIdentity)
	rec, err := p.cw.RecoverInPlace(ctx, protocol.Position{StreamID: p.identity, Seq: reached})
	if err != nil {
		return err
	}
	state := snapshot{state: p.core.State(), presence: p.presenceAt}
	if p.held != nil && p.held.before != nil {
		state = *p.held.before
	}
	var waiting []protocol.Source
	if p.held != nil {
		waiting = append(waiting, p.held.src)
	}
	waiting = append(waiting, p.incoming...)
	p.pendingInPlace = &inPlace{
		rec:     rec,
		kept:    &keptCheckpoint{through: reached, storedThrough: storedThrough, state: state, source: p.identity, mailboxes: p.coveredIdentity, covered: covered},
		waiting: waiting,
		offered: len(p.incoming),
	}
	p.restoredDisk = nil
	return p.resumeInPlace(ctx)
}

// resumeInPlace takes the pending recovery in place (pendingInPlace) to its rebuild's start. It
// reads the partition's context, authority and wake keys at a new witness first
// (readRestoredDisk), whatever restore the recovery found, since an ordinary commit can land a
// checkpoint above a restore of envoy_fanout before the owner reads the restore, and the recovery
// then owes no rebuild of its own: the owner's next commit makes them what its state holds
// (commitProgress). Then the owner keeps the checkpoint its commits name until the rebuild ends
// (kept), and its core starts again after the rebuild's start, as at an activation (resetInPlace);
// it commits the kept checkpoint at once where the recovery decided a rebuild, before the
// rebuild's first marker; and the rebuild starts, storing the gap markers the recovery owes
// (store.CopyWriter.StartRebuild). A read that fails, or a later step that fails, leaves the
// recovery pending for the next call, which reads again at a new witness where no read has ended
// and starts the core again only where it has not.
func (p *Partition) resumeInPlace(ctx context.Context) error {
	pending := p.pendingInPlace
	if !pending.reset && p.restoredDisk == nil {
		disk, err := p.readRestoredDisk(ctx)
		if err != nil {
			return p.repairReadFailed(ctx, err)
		}
		p.restoredDisk = disk
	}
	rec := pending.rec
	if !pending.reset {
		if err := p.resetInPlace(pending); err != nil {
			return err
		}
		pending.reset = true
	}
	if err := p.seedCoverage(ctx, nil); err != nil {
		return err
	}
	p.startRebuildFloor(nil)
	p.prepareContextReplays(rec)
	if rec.OpenRebuild() != nil {
		if err := p.commitProgress(ctx); err != nil {
			return err
		}
	}
	rebuild, err := p.cw.StartRebuild(ctx, rec, p)
	if err != nil {
		return err
	}
	p.rebuild, p.pendingInPlace = rebuild, nil
	p.watchBoundary(p.rebuild)
	return nil
}

// resetInPlace starts the owner again from pending's recovery: its unsettled sources are decided
// again by the rebuild, the sources it took past the boundary that the restored stream still holds
// wait for their turn after it, as those it keeps behind a gap wait behind it (survivors), and
// where ENVOY_NOTIFICATIONS has a new identity, partition 0's authority writer begins a new term of
// its chains (store.AuthorityWriter.Forget).
func (p *Partition) resetInPlace(pending *inPlace) error {
	rec := pending.rec
	waiting := append(slices.Clone(pending.waiting), p.incoming[pending.offered:]...)
	p.held, p.queue, p.window, p.lowSettledAt = nil, nil, nil, time.Time{}
	p.stopDrains()
	p.aboveCheckpoint.Set(len(p.window))
	p.incoming, p.behind = survivors(rec, waiting), survivors(rec, p.behind)
	next := p.core.State()
	next.Applied = rec.After
	core, err := protocol.New(protocol.Config{
		Partition: p.partition, Partitions: p.cfg.Partitions, AgentInputAfter: p.cfg.AgentInputAfter,
		Recovery: rec.Chain, ScopePermits: p.cfg.ScopePermits,
		FreshnessWindow: p.cfg.FreshnessWindow, SourceCheck: p.cfg.SourceCheck, PublisherSourceAllowed: p.cfg.PublisherSourceAllowed,
		AbsenceLimit: p.cfg.AbsenceLimit, WakeAfter: p.cfg.WakeAfter,
	}, next)
	if err != nil {
		return err
	}
	p.core = core
	if p.identity != rec.Chain.Identity {
		// The deliveries since the last CommitStep are the replaced stream's, which the owner
		// drops unacknowledged (store.Owner.ObserveNotifications).
		p.deliveries = nil
		if p.authority != nil {
			p.authority.Forget()
		}
	}
	p.identity = rec.Chain.Identity
	p.seen, p.settled = rec.After.Seq, rec.After.Seq
	p.rec, p.rebuilding, p.kept = rec, true, pending.kept
	return nil
}

// readRestoredDisk reads the partition's context, authority and wake keys of envoy_fanout at a
// new witness of its checkpoint (store.Owner.WitnessRepair, store.ReadState), from the first chunk.
func (p *Partition) readRestoredDisk(ctx context.Context) (map[string][]byte, error) {
	witness, err := p.owner.WitnessRepair(ctx)
	if err != nil {
		return nil, err
	}
	return store.ReadState(ctx, p.client, p.log, witness, store.ContextPrefix(p.partition), store.AuthorityKey(p.partition, ""), store.WakePrefix(p.partition))
}

// repairReadFailed answers err, a failure of readRestoredDisk: the owner's stop, ctx's error once
// ctx ended, err itself where the owner key moved (store.ErrSuperseded), and otherwise err as a read
// that decides nothing (store.ErrUndecided), which the recovery's next call makes again at a new
// witness, as recoverAfterHold makes its reads again: an unwitnessed or undecided read among them,
// a refused or unanswered witness rewrite, a failed read of the checkpoint or of the stream's
// identity, a hold of the replica's clock skew (store.ErrClockSkewHold) and a refused or
// unanswered state read.
func (p *Partition) repairReadFailed(ctx context.Context, err error) error {
	if stop := p.stopped(ctx); stop != nil {
		return stop
	}
	if errors.Is(err, store.ErrSuperseded) || errors.Is(err, store.ErrUndecided) {
		return err
	}
	return fmt.Errorf("%w: the read of the state keys a recovery in place found: %w", store.ErrUndecided, err)
}

// readHeads makes the owner's head-record adapter of the epoch of the bucket's source now, and
// keeps the epoch the bucket's latest restore began, 0 with none (store.ReadHeadEpochs), and the
// storage connection's marks of a writer hold before the read (store.HoldMarks): at its
// activation, at each recovery in place, since the restore it recovers from may have attached the
// next epoch's consumer, and after each writer hold.
func (p *Partition) readHeads(ctx context.Context) error {
	reconnects, violation := store.HoldMarks(p.client.Conn)
	epochs, err := store.ReadHeadEpochs(ctx, p.client)
	if err != nil {
		return err
	}
	p.bucketRestore = 0
	if epochs.Restored {
		p.bucketRestore = epochs.First
	}
	p.bucketReconnects, p.bucketViolation = reconnects, violation
	p.heads = store.NewHeadRecords(store.LeaderBucket{Client: p.client, Log: p.log, Unreadable: p.cfg.Unreadable}, epochs.Last)
	return nil
}

// readControl reads ENVOY_CONTROL's identity at its leader through its recovery records
// (store.StreamRecords), the identity the core takes with each source: a pass decides only where it
// names it.
func (p *Partition) readControl(ctx context.Context) error {
	chain, err := store.StreamRecords(p.client).Read(ctx, topology.ControlStream)
	if err != nil {
		return err
	}
	p.control = chain.Identity
	return nil
}

// survivors are the sources of sources that the stream recovered from, rec, still holds past its
// boundary, under its identity.
func survivors(rec *store.Recovery, sources []protocol.Source) []protocol.Source {
	var out []protocol.Source
	for _, src := range sources {
		if seq, ok := rec.Chain.Map(src.StreamID, src.Seq); ok && seq == src.Seq && seq > rec.Through {
			src.StreamID = rec.Chain.Identity
			out = append(out, src)
		}
	}
	return out
}

// recoverAfterHold is RecoverAfterHold with every step of the rebuild it begins, each step whose
// read decides nothing again (undecided). A read before the recovery in place (readAfterHold) that
// the storage connection refused while nats.go reconnects it, or that failed while it reconnected,
// refuses nothing and stops nothing: the owner writes nothing until the connection is back
// (awaitReconnection), and then makes those reads again from the first. A writer hold may have come
// and gone while the connection reconnected, so the owner reads ENVOY_CONTROL's identity, the
// chains of recovery records and ENVOY_MAILBOXES' identity again before its next write. Any other
// failure of those reads, one with no answer within its wait or one a copy that names no leader
// answered, decides nothing either: they are made again from the first a retry interval later.
// A recovery already accepted is resumed first (resumeInPlace), so a failed repair read loses
// neither the recovery nor what the owner had when it accepted it. Once the rebuild has ended, it
// commits the settled checkpoint, which closes the open rebuild and any remaining repair
// (restoredDisk), since a routed owner commits at no interval of its own. A closing commit that
// fails without stopping the owner is made again at each later call until it lands, and the owner
// keeps its partition.
func (p *Partition) recoverAfterHold(ctx context.Context) error {
	for p.rebuild == nil {
		if p.pendingInPlace != nil {
			if err := p.resumeInPlace(ctx); err != nil {
				return err
			}
			continue
		}
		reconnects := p.client.Conn.Stats().Reconnects
		restored, err := p.readAfterHold(ctx)
		if err != nil && (errors.Is(err, bus.ErrReconnecting) || p.client.Conn.Stats().Reconnects != reconnects) {
			if err := p.awaitReconnection(ctx, err); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			if err = p.undecided(ctx, "the reads after a possible writer hold", fmt.Errorf("%w: %w", store.ErrUndecided, err)); err != nil {
				return err
			}
			continue
		}
		if !restored {
			return p.commitRebuildClose(ctx)
		}
		if err := p.recoverInPlace(ctx); err != nil {
			return err
		}
	}
	if err := p.rebuildCommitting(ctx); err != nil {
		return err
	}
	p.closeRebuild = true
	return p.commitRebuildClose(ctx)
}

func (p *Partition) commitRebuildClose(ctx context.Context) error {
	if !p.closeRebuild {
		return nil
	}
	if err := p.CommitStep(ctx); err != nil {
		if stop := p.stopped(ctx); stop != nil {
			return stop
		}
		p.log.Warn("the owner could not commit its checkpoint after its rebuild; it retries at its next turn", "error", err)
		return nil
	}
	p.closeRebuild = false
	return nil
}

// awaitReconnection waits, after err, a read the storage connection refused or lost while nats.go
// reconnects it, until the connection is back (store.AwaitReconnection), and answers nil then. It
// answers the owner's stop where the owner has stopped, ctx's error once ctx ends, and err where the
// connection closed, since nothing reconnects a closed connection.
func (p *Partition) awaitReconnection(ctx context.Context, err error) error {
	if stop := p.stopped(ctx); stop != nil {
		return stop
	}
	p.log.Warn("a read after a possible writer hold failed while the storage connection reconnects; the owner writes nothing and reads again once the connection is back", "error", err)
	if store.AwaitReconnection(ctx, p.client.Conn) {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// Start opens the owner's steps once its activation has begun the rebuild: it opens the partition's
// durable, which a routed owner has none of, starts its readers of envoy_presence and
// envoy_session_positions together, each through the partition's reader durable reset to the
// position the recovered checkpoint names (store.Owner.ReadReaders), commits its first checkpoint,
// so its later batches accept it, reads its oldest owed source (ReadOwedNow), and subscribes to its
// partition's retire route (RetireSubject), which Run or Turn serves. While the rebuild runs, its
// commits name the rebuild's progress with the rebuild the recovery decided (commitProgress), at
// least once each checkpoint interval and wherever the window is full. A bucket whose stream
// carries no identity refuses the activation, naming the bucket. The owner's steps refuse to run
// before it.
func (p *Partition) Start(ctx context.Context) error {
	if err := p.cfg.mayServe(ctx); err != nil {
		return err
	}
	switch {
	case p.started:
		return errors.New("scan: the owner has started already")
	case p.owner == nil:
		return errors.New("scan: the owner starts only once its activation has ended")
	}
	var err error
	if !p.routed {
		open, cancel := context.WithTimeout(ctx, store.OpenRequestWait)
		p.durable, err = p.js.Consumer(open, bus.Stream, Durable(p.partition))
		cancel()
		if err != nil {
			return fmt.Errorf("scan: open partition %d's durable %s: %w", p.partition, Durable(p.partition), err)
		}
	}
	if p.presence, p.positions, err = p.owner.ReadReaders(ctx, p.cfg.Partitions,
		ReaderDurable(native.PresenceBucket, p.partition), p.recorded.presence,
		ReaderDurable(native.PositionsBucket, p.partition), p.recorded.positions); err != nil {
		return err
	}
	p.started = true
	if err := p.CommitStep(ctx); err != nil {
		return err
	}
	p.readOwedIfDue(ctx, p.lagClock().Now())
	return p.subscribeRetires(ctx)
}

// errNotStarted refuses a step of an owner that Start has not started.
var errNotStarted = errors.New("scan: the owner's steps run only once Start has started it")

// Counts are this activation's counts; source and sender-notice counts exclude recovery replay.
func (p *Partition) Counts() Counts {
	c := Counts{
		Stored: p.stored.Load(), RefusedSenderNotices: p.refusedSenderNotices.Load(),
		Maxima: Maxima{
			MaxUnsettled:       map[uint32]int{p.partition: int(p.maxUnsettled.Load())},
			MaxAboveCheckpoint: map[uint32]int{p.partition: int(p.maxAboveCheckpoint.Load())},
			MaxCommitLagMillis: map[uint32]int{p.partition: int(time.Duration(p.maxCommitLag.Load()).Milliseconds())},
		},
	}
	if p.owner != nil {
		peaks := p.owner.Peaks()
		c.MaxCommitsPerSecond = map[uint32]int{p.partition: peaks.CommitsPerSecond}
		c.MaxLiveNonces = map[uint32]int{p.partition: peaks.LiveNonces}
		c.MaxNonceMarkers = map[uint32]int{p.partition: peaks.NonceMarkers}
	}
	if p.positions != nil {
		c.Receipts, c.RefusedReceipts, c.DeliveredAgain = p.positions.Receipts(), p.positions.RefusedReceipts(), p.positions.DeliveredAgain()
	}
	if p.cw != nil {
		c.ForeignDuplicates, c.MsgIDRefused = p.cw.ForeignDuplicates(), p.cw.MsgIDRefused()
		c.UnconfirmedDuplicates = p.cw.UnconfirmedDuplicates()
	}
	return c
}

// TakeWindowMaxAboveCheckpoint ends the owner's current timed window and answers the most decided
// sources it held above its committed checkpoint at once in it (window, WindowMax.Take).
func (p *Partition) TakeWindowMaxAboveCheckpoint() int { return p.aboveCheckpoint.Take() }

// State is the core's state as of the last source it decided (store.RebuildArm).
func (p *Partition) State() protocol.State { return p.core.State() }

func (p *Partition) Partitions() uint32 { return p.cfg.Partitions }

// BoundaryWait sets the partition's wait="boundary" series of Config.LandingWait to wait, in
// seconds (store.RebuildArm). It reads only what the owner never changes, so the rebuild's read of
// its boundary calls it beside the owner's steps.
func (p *Partition) BoundaryWait(wait time.Duration) {
	p.cfg.LandingWait.Set(wait.Seconds(), strconv.FormatUint(uint64(p.partition), 10), LandingWaitBoundary)
}

// The values of envoy_fanout_landing_wait_seconds' wait label: the head reads' landing wait before
// any copy at an owner's start (R6), and the restore boundary's wait beside the rebuild's copies.
const (
	LandingWaitStart    = "start"
	LandingWaitBoundary = "boundary"
)

// Process processes src, a source of the copy writer's rebuild, as CopyStep processes a source it
// takes, and returns once every write src owes is stored (store.RebuildArm): it decides src,
// resolves any read the core holds it for, and stores each copy and marker it owes, in order,
// storing again under the same id after each refusal. Partition 0's owner runs its authority
// passes meanwhile, so a rebuilt repository event the core holds for a pass gets one.
func (p *Partition) Process(ctx context.Context, src protocol.Source) error {
	if err := p.decide(ctx, src); err != nil {
		return err
	}
	p.seen = max(p.seen, src.Seq)
	for {
		if err := p.drain(ctx); err != nil {
			return err
		}
		if p.held == nil && len(p.queue) == 0 {
			return nil
		}
		// The pass ends on this goroutine before the owner's next step (runPass), which the
		// delivery-promise model's stepping, no step between a pass's copy and its record, depends on.
		if err := p.passIfDue(ctx); err != nil {
			return err
		}
		if err := p.clock.Sleep(ctx, p.retryEvery()); err != nil {
			return err
		}
		if err := p.stopped(ctx); err != nil {
			return err
		}
		if p.held != nil {
			if err := p.resolve(ctx); err != nil {
				return err
			}
		}
	}
}

// CopyStep is the first of a source's two steps. It recovers in place first where a writer hold
// came with a restore (RecoverAfterHold); otherwise it takes the partition's next source
// (receive), or, where the core holds a source for a read, reads for it again; decides it; and
// stores every copy and marker the queue owes, in source order, as drain says. While Config.Batch
// decided sources sit above the committed checkpoint it takes no source, and only stores again:
// the CommitStep after it makes room once the first of them is settled. It neither moves the
// checkpoint nor acknowledges anything: CommitStep does both. It returns once it has begun a
// recovery in place, decided one source, read again for the held one or stored again at a full
// window, or once ctx ends. It refuses to run while a rebuild runs: RebuildStep takes its steps.
func (p *Partition) CopyStep(ctx context.Context) error {
	if !p.started {
		return errNotStarted
	}
	if p.rebuild != nil {
		return errors.New("scan: the owner decides no source of its own while its rebuild runs")
	}
	if began, err := p.RecoverAfterHold(ctx); err != nil || began {
		return err
	}
	for {
		if err := p.stopped(ctx); err != nil {
			return err
		}
		if p.held != nil {
			if err := p.resolve(ctx); err != nil {
				return err
			}
			return p.drain(ctx)
		}
		if p.uncommitted() >= p.batch() {
			return p.drain(ctx)
		}
		if len(p.incoming) > 0 {
			if err := p.decideNext(ctx); err != nil {
				return err
			}
			return p.drain(ctx)
		}
		if err := p.receive(ctx, 1, p.checkpointEvery()); err != nil {
			return err
		}
	}
}

// CommitStep is the second of a source's two steps. It commits one state batch (commitProgress);
// then the owner holds each delivery since the last CommitStep, acknowledging each the committed
// checkpoint covers (store.Owner.Hold), and the rest at the commit that covers them. A step with
// nothing new commits nothing, and still holds the deliveries. While a recovery in place has not
// started its rebuild (resumeInPlace), it commits and holds nothing and answers ErrUndecided: no
// checkpoint passes state keys the recovery has not read yet.
func (p *Partition) CommitStep(ctx context.Context) error {
	if !p.started {
		return errNotStarted
	}
	if err := p.stopped(ctx); err != nil {
		return err
	}
	if p.pendingInPlace != nil {
		return fmt.Errorf("%w: the recovery in place has not started its rebuild", store.ErrUndecided)
	}
	if err := p.commitProgress(ctx); err != nil {
		return err
	}
	for len(p.deliveries) > 0 {
		d := p.deliveries[0]
		if err := p.owner.Hold(d.seq, d.delivery); err != nil {
			p.release()
			return err
		}
		p.deliveries[0] = delivery{}
		p.deliveries = p.deliveries[1:]
	}
	p.deliveries = nil
	return nil
}

// commitProgress commits the checkpoint through the last source before the first unsettled one,
// or the core holds, and the state keys of envoy_fanout that changed by then, the core's state as
// of that source, where either, an identity or the last restore passed moved since the last
// commit, or the positions reader weighed a write of the partition's sessions since. The checkpoint
// names each reader's position in the same batch: the presence reader's that the committed state
// holds, and the last write the positions reader weighed, whose receipts it has counted. While a
// rebuild in place runs, the rebuild starts below the committed checkpoint, and the commit names
// what the owner kept when it recovered in place (kept) instead: the source it had reached then,
// its state as of that source and the identities before the restore, with the restore before it as
// the last one passed, so a checkpoint never goes back and an owner that recovers the partition
// before the rebuild ends still owes the restore's rebuild. During an activation's rebuild the
// commit names the rebuild's progress under the identities the owner reads now, once it has settled
// a source past the rebuild's start: before that the checkpoint the recovery stored stands
// (store.CopyWriter.StoreOpenRebuild), from which a recovery takes again the restored mailbox
// stream's copies of that source as stored. Until the rebuild ends each commit carries the rebuild
// the recovery decided (store.Recovery.OpenRebuild) with its progress, which a recovery resumes
// after: the last source the rebuild has settled that the state the commit stores covers. During
// a rebuild in place, progress is capped at the acceptance-time settled source mapped into the
// rebuild's stream (listenerwire.RecoveryChain.Map), so it cannot skip sources whose copies the
// kept mailbox identity never stored. Progress is omitted where the identities do not link.
// The first commit after the rebuild carries none. Each commit names the lowest source a held
// session holds back (lowestHeld), and none once no hold stands; a change of that pair alone is
// committed too, so the batch that ends a hold on a quiet stream rewrites it.
// Each commit covers the newest write of the partition in ENVOY_MAILBOXES under the identity it
// names (store.CopyWriter.NewestWrite), from the activation's on, which starts at the newer of the
// recovered checkpoint's coverage under that identity and the term's mailbox-fence version, and,
// while a rebuild is open, names as its open-copy floor the coverage under that identity when the
// rebuild began, or the recovered checkpoint's floor of the rebuild it resumes where that is lower.
// After a recovery in place, the commit first makes the partition's context, authority and wake
// keys what its state holds over the keys the recovery read (restoredDisk, reconcile), even where
// neither the checkpoint nor the state moved, in batches whose last carries the checkpoint
// (store.Owner.CommitRepair). A repair that owes nothing and moves no checkpoint commits nothing and
// ends the repair; a repair that fails leaves the commit's progress, saved state and repair as they
// were, for the next commit to make again.
func (p *Partition) commitProgress(ctx context.Context) error {
	through, state := p.checkpointState()
	identity, mailboxes := p.identity, ""
	if k := p.kept; k != nil {
		through, state, identity, mailboxes = k.through, k.state, k.source, k.mailboxes
	}
	changed, next, err := p.changes(state.state, through)
	if err != nil {
		return err
	}
	weighed := p.positions.Weighed()
	held, holding := p.lowestHeld(through)
	var heldSeq *uint64
	if holding {
		heldSeq = &held.Seq
	}
	var open *listenerwire.FanoutOpenRebuild
	if p.rec != nil && p.rec.OpenRebuild() != nil {
		decided := *p.rec.OpenRebuild()
		decided.Progress = nil
		progress, recorded := p.settled, true
		if k := p.kept; k != nil {
			covered, linked := p.rec.Chain.Map(k.source, k.storedThrough)
			progress, recorded = min(progress, covered), linked
		}
		if recorded && progress > decided.After {
			decided.Progress = &progress
		}
		open = &decided
		if p.kept == nil && p.rec.Checkpoint != nil && through <= decided.After {
			return nil
		}
	}
	checkpointChanged := !p.committed || through != p.accepted || weighed != p.weighed ||
		identity != p.checkpoint.SourceStreamID || p.restore.RecoveryID != p.checkpoint.RecoveryID ||
		!reflect.DeepEqual(open, p.checkpoint.OpenRebuild) ||
		held.StreamID != p.checkpoint.LowestHeldStreamID || !reflect.DeepEqual(heldSeq, p.checkpoint.LowestHeldSeq)
	if p.restoredDisk == nil && !checkpointChanged && len(changed) == 0 {
		p.storedOpen = p.checkpoint.OpenRebuild
		return nil
	}
	if mailboxes == "" {
		if mailboxes, err = p.cw.MailboxStreamID(ctx); err != nil {
			return err
		}
	}
	partitions := uint64(p.cfg.Partitions)
	checkpoint := listenerwire.FanoutCheckpoint{SourceStreamID: identity, SourceSeq: through, MailboxStreamID: mailboxes, Partitions: &partitions}
	if p.restore.RecoveryID != "" {
		restored := p.restore.RestoredThrough
		checkpoint.RecoveryID, checkpoint.RestoredThrough = p.restore.RecoveryID, &restored
	}
	if cut := state.state.Cut; cut != nil {
		seq := cut.Seq
		checkpoint.CutStreamID, checkpoint.CutSeq = cut.StreamID, &seq
	}
	if pass := state.state.LastPass; pass != nil {
		seq := pass.Seq
		checkpoint.PassStreamID, checkpoint.PassControlStreamID = pass.Notifications, pass.Control
		checkpoint.LastPassSeq, checkpoint.LastPassAt = &seq, pass.At
	}
	if presence := state.presence; presence.StreamID != "" {
		seq := presence.Seq
		checkpoint.PresenceStreamID, checkpoint.PresenceSeq = presence.StreamID, &seq
	}
	positions := p.positions.Position()
	checkpoint.PositionsStreamID, checkpoint.PositionsSeq = positions.StreamID, &positions.Seq
	checkpoint.OpenRebuild = open
	checkpoint.LowestHeldStreamID, checkpoint.LowestHeldSeq = held.StreamID, heldSeq
	checkpoint.CoveredCopySeq = p.coverage(mailboxes)
	if k := p.kept; k != nil && k.covered != nil && (checkpoint.CoveredCopySeq == nil || *checkpoint.CoveredCopySeq < *k.covered) {
		checkpoint.CoveredCopySeq = k.covered
	}
	if open != nil && p.rebuildFloorIdentity == mailboxes {
		floor := p.rebuildFloor
		checkpoint.OpenCopyFloorSeq = &floor
	}
	if p.restoredDisk != nil {
		if err := p.reconcile(changed, next); err != nil {
			return err
		}
		committed, err := p.owner.CommitRepair(ctx, checkpoint, changed, p.restoredDisk, checkpointChanged)
		if err != nil {
			return err
		}
		if !committed {
			p.restoredDisk = nil
			p.storedOpen = p.checkpoint.OpenRebuild
			return nil
		}
		p.checkpoint = checkpoint
	} else if err := p.commit(ctx, checkpoint, changed); err != nil {
		return err
	}
	p.storedOpen = open
	p.committed, p.accepted, p.saved, p.weighed = true, through, next, weighed
	p.dropJoined(through)
	p.releaseContextCopies()
	if len(p.window) >= p.batch() && !p.lowSettledAt.IsZero() {
		p.noteLag(p.clock.Now())
	}
	passed := 0
	for passed < len(p.window) && p.window[passed] <= through {
		passed++
	}
	p.window, p.lowSettledAt = p.window[passed:], time.Time{}
	p.aboveCheckpoint.Set(len(p.window))
	p.restoredDisk = nil
	return nil
}

func (p *Partition) coverage(mailboxes string) *uint64 {
	covered := uint64(0)
	if p.coveredIdentity == mailboxes {
		covered = p.covered
	}
	if identity, newest := p.cw.NewestWrite(); identity == mailboxes {
		covered = max(covered, newest)
	}
	if covered == 0 {
		return nil
	}
	return &covered
}

func (p *Partition) seedCoverage(ctx context.Context, recovered *listenerwire.FanoutCheckpoint) error {
	mailboxes, err := p.cw.MailboxStreamID(ctx)
	if err != nil || mailboxes == p.coveredIdentity {
		return err
	}
	p.coveredIdentity, p.covered = mailboxes, p.owner.MailboxFence().Seq
	if recovered != nil && recovered.MailboxStreamID == mailboxes && recovered.CoveredCopySeq != nil {
		p.covered = max(p.covered, *recovered.CoveredCopySeq)
	}
	return nil
}

func (p *Partition) startRebuildFloor(recovered *listenerwire.FanoutCheckpoint) {
	p.rebuildFloorIdentity, p.rebuildFloor = p.coveredIdentity, p.covered
	if covered := p.coverage(p.coveredIdentity); covered != nil {
		p.rebuildFloor = *covered
	}
	if p.rec != nil && p.rec.MailboxFloor() != 0 {
		p.rebuildFloor = min(p.rebuildFloor, p.rec.MailboxFloor())
	}
	if recovered != nil && recovered.OpenRebuild != nil && recovered.MailboxStreamID == p.coveredIdentity && recovered.OpenCopyFloorSeq != nil {
		p.rebuildFloor = min(p.rebuildFloor, *recovered.OpenCopyFloorSeq)
	}
}

// maxStateKeys is the most state keys commit gives one Advance: below the 999 one state batch
// carries beside its checkpoint.
const maxStateKeys = 900

// commit advances the owner to checkpoint with the changed state keys and commits it. Where more
// keys changed than one batch carries, the batches before the last carry the checkpoint the owner
// committed last, so no checkpoint is committed ahead of a state it does not carry.
func (p *Partition) commit(ctx context.Context, checkpoint listenerwire.FanoutCheckpoint, changed map[string][]byte) error {
	keys := slices.Sorted(maps.Keys(changed))
	for len(keys) > maxStateKeys && p.committed {
		batch := make(map[string][]byte, maxStateKeys)
		for _, key := range keys[:maxStateKeys] {
			batch[key] = changed[key]
		}
		keys = keys[maxStateKeys:]
		if err := p.owner.Advance(ctx, p.checkpoint, batch); err != nil {
			return err
		}
		if err := p.owner.Checkpoint(ctx); err != nil {
			return err
		}
	}
	batch := make(map[string][]byte, len(keys))
	for _, key := range keys {
		batch[key] = changed[key]
	}
	if err := p.owner.Advance(ctx, checkpoint, batch); err != nil {
		return err
	}
	if err := p.owner.Checkpoint(ctx); err != nil {
		return err
	}
	p.checkpoint = checkpoint
	return nil
}

// Pass runs one pass of partition 0's authority writer (store.AuthorityWriter.Pass). A record the
// copy fence refused stops the owner (store.ErrFenceRefused), and Pass answers the stop. A pass
// that could not store a record for any other cause is a control write the partition could not
// store: from then on no source past the last one decided is copied until a pass stores, and Pass
// answers the pass's error. An owner of another partition refuses it.
func (p *Partition) Pass(ctx context.Context) error {
	if p.authority == nil {
		return fmt.Errorf("scan: partition %d's owner writes no authority: partition 0's does", p.partition)
	}
	return p.passed(ctx, p.authority.Pass(ctx))
}

// passed takes err, the answer of partition 0's authority pass, as Pass says. A failed pass answers
// the owner's stop, or ctx's error where ctx has ended, rather than hold control: ctx is Pass's
// caller's, or p.running, which only Close ends, for a pass of the partition's own (runPass). It
// reads and writes the state of the partition's steps, so it runs on their goroutine, never on a
// pass's own.
func (p *Partition) passed(ctx context.Context, err error) error {
	if err == nil {
		p.controlHeld = false
		return nil
	}
	if stop := p.stopped(ctx); stop != nil {
		return stop
	}
	if !p.controlHeld {
		p.controlHeld, p.controlAfter = true, p.decided()
	}
	return fmt.Errorf("scan: partition 0's authority pass stored nothing; no source past %d is copied until a pass stores: %w", p.controlAfter, err)
}

// passIfDue runs partition 0's pass where its interval has come: at once on taking the partition,
// and each PassEvery after the last pass began. A refused pass is reported, and the next comes at
// the next interval. Where ctx ends while the pass is under way, it answers ctx's error and the
// pass goes on (runPass).
func (p *Partition) passIfDue(ctx context.Context) error {
	if p.authority == nil || p.clock.Now().Before(p.nextPass) {
		return nil
	}
	p.nextPass = p.clock.Now().Add(cmp.Or(p.cfg.Authority.PassEvery, store.AuthorityPassEvery))
	err := p.runPass(ctx)
	if p.passing != nil {
		return err
	}
	return p.refused(ctx, err)
}

// refused answers err, the error of partition 0's pass, with the end of the run that took it: the
// owner's stop, or ctx's error once ctx has ended. Otherwise it reports err, and the next pass comes
// at its next interval.
func (p *Partition) refused(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if stop := p.stopped(ctx); stop != nil {
		return stop
	}
	p.log.Warn("partition 0's authority pass was refused; it runs again at its next interval", "error", err)
	return nil
}

// runPass runs partition 0's authority pass on a context that ctx's end does not cut and the end
// of the partition's intervals (Close) does, and answers the pass's error, or ctx's where ctx ends
// first. A write of the pass cut before its answer has an unknown outcome, which stops the owner,
// so the end of an owner's run cuts none: the run starts no next pass, and the one under way goes
// on until it ends, which Drain, or the next run before its first step, waits for (passing). The
// pass's goroutine runs the authority writer's pass alone; this goroutine takes its answer
// (passed).
func (p *Partition) runPass(ctx context.Context) error {
	if err := p.awaitPass(ctx); err != nil {
		return err
	}
	if err := p.running.Err(); err != nil {
		return err
	}
	passCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(p.running, cancel)
	done := make(chan error, 1)
	p.runs.Add(1)
	go func() {
		defer p.runs.Done()
		defer stop()
		defer cancel()
		done <- p.authority.Pass(passCtx)
	}()
	select {
	case err := <-done:
		return p.passed(p.running, err)
	case <-ctx.Done():
		p.passing = done
		return ctx.Err()
	}
}

// awaitPass waits for partition 0's pass that the last run ended under (runPass), and takes its
// answer as passIfDue takes the answer of one that ends within its run, so its caller takes no step
// beside the pass and keeps the pass's answer. No deadline bounds the wait, only ctx's end, Close
// or the owner's stop: the authority writer stores the pass record again each retry interval for as
// long as ENVOY_NOTIFICATIONS refuses it for room (writePass, in store). The scan arm and the router
// run each owner once and then end it, so only a caller that drives a Partition again by hand,
// after a run or turn whose ctx ended under a pass, waits here.
func (p *Partition) awaitPass(ctx context.Context) error {
	if p.passing == nil {
		return nil
	}
	select {
	case err := <-p.passing:
		p.passing = nil
		return p.refused(ctx, p.passed(p.running, err))
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Run takes the partition's two steps until ctx ends or its owner stops, and answers why. Each
// turn runs partition 0's pass where it is due, takes the retire step of each retire its route or
// its arm handed it (Arm.Retire), reads for a held source again, or decides each source its last
// pull delivered, then stores what the queue owes; once each checkpoint interval it checks absence
// (CheckAbsence) and takes CommitStep, and between them it takes CommitStep at once wherever its
// window is full and a commit makes room in it (commitDue); once each LagReadEvery it reads its
// oldest owed source (ReadOwedNow); and each turn ends by publishing the sessions it holds
// (HeldSessions). Its first turn first waits for partition 0's pass that the run before it ended
// under, however long that pass takes (awaitPass). Past that, a pull waits at most until the next
// checkpoint or read is due, so a retire waits at most that long for its turn. Where a read of the
// sources a delivery skipped found damage, the owner takes no step until the damage ends
// (store.Owner.HoldDamaged), and then reads them again. A step's read that decides nothing
// (store.ErrUndecided), among them each read after a writer hold whose request failed
// (recoverAfterHold), is made again a retry interval later and ends nothing. Where the run ends
// with another error while ctx runs, the owner stops (Abandon).
func (p *Partition) Run(ctx context.Context) error {
	err := p.run(ctx)
	p.Abandon(ctx, err)
	return err
}

func (p *Partition) run(ctx context.Context) error {
	if !p.started {
		return errNotStarted
	}
	commitAt := p.clock.Now().Add(p.checkpointEvery())
	for {
		if err := p.stopped(ctx); err != nil {
			return err
		}
		if err := p.turn(ctx, &commitAt); err != nil {
			if err = p.undecided(ctx, "a step of the owner's turn", err); err != nil {
				if stop := p.stopped(ctx); stop != nil {
					return stop
				}
				return err
			}
		}
	}
}

// turn is one turn of Run; commitAt is when its checkpoint interval ends, which the turn that
// takes the interval's CommitStep moves.
func (p *Partition) turn(ctx context.Context, commitAt *time.Time) error {
	if err := p.awaitPass(ctx); err != nil {
		return err
	}
	if err := p.owner.HoldDamaged(ctx); err != nil {
		return err
	}
	if err := p.recoverAfterHold(ctx); err != nil {
		return err
	}
	// The pass ends on this goroutine before the owner's next step (runPass), which the
	// delivery-promise model's stepping, no step between a pass's copy and its record, depends on.
	if err := p.passIfDue(ctx); err != nil {
		return err
	}
	if err := p.holdTurn(ctx); err != nil {
		return err
	}
	if err := p.retireTurn(ctx); err != nil {
		return err
	}
	switch {
	case p.held != nil:
		if err := p.resolve(ctx); err != nil {
			return err
		}
		if p.held != nil {
			if err := p.clock.Sleep(ctx, min(p.retryEvery(), max(commitAt.Sub(p.clock.Now()), time.Millisecond))); err != nil {
				return err
			}
		}
	case len(p.incoming) == 0:
		wait := min(commitAt.Sub(p.clock.Now()), p.untilPass(), p.owedAt.Sub(p.lagClock().Now()))
		if len(p.wakes) > 0 {
			wait = min(wait, p.wakeAt.Sub(p.clock.Now()))
		}
		if len(p.queue) > 0 {
			wait = min(wait, p.retryEvery())
		}
		wait = max(wait, 10*time.Millisecond)
		if room := p.room(); room > 0 {
			if err := p.receive(ctx, room, wait); err != nil {
				return err
			}
		} else if err := p.clock.Sleep(ctx, wait); err != nil {
			return err
		}
	}
	for len(p.incoming) > 0 && p.held == nil && p.uncommitted() < p.batch() {
		if err := p.decideNext(ctx); err != nil {
			return err
		}
	}
	if err := p.drain(ctx); err != nil {
		return err
	}
	p.noteSettled()
	if err := p.sendWakesIfDue(ctx, p.clock.Now()); err != nil {
		return err
	}
	now := p.clock.Now()
	interval := !now.Before(*commitAt)
	if interval {
		if err := p.CheckAbsence(ctx, now); err != nil {
			return err
		}
		*commitAt = now.Add(p.checkpointEvery())
	}
	if interval || p.commitDue() {
		if err := p.CommitStep(ctx); err != nil {
			if stop := p.stopped(ctx); stop != nil {
				return stop
			}
			p.log.Warn("the owner could not commit its checkpoint; it commits at its next interval or full window", "error", err)
		}
		p.publishHolds(ctx)
	}
	p.readOwedIfDue(ctx, p.lagClock().Now())
	return nil
}

// Abandon stops the partition's owner (store.Owner.Abandon) where its run, Run or a routed owner's
// loop of Turn, ended with err, an error that is neither the owner's stop nor ctx's end: nothing
// runs the partition after it, so its liveness must age out for another replica to take it.
func (p *Partition) Abandon(ctx context.Context, err error) {
	if err == nil || p.owner == nil || ctx.Err() != nil || p.owner.Err() != nil {
		return
	}
	p.log.Warn("the partition's run ended; its owner stops, and another replica takes the partition once its liveness ages out", "error", err)
	_ = p.owner.Abandon(err)
}

// untilPass is how long until partition 0's next pass, or a checkpoint interval for another
// partition.
func (p *Partition) untilPass() time.Duration {
	if p.authority == nil {
		return p.checkpointEvery()
	}
	return p.nextPass.Sub(p.clock.Now())
}

// Drain ends the owner's activation in order: it waits, until ctx ends, for partition 0's pass the
// run ended under (runPass), so a drain cuts no write of a pass that ends within its bound, and at
// ctx's end the pass is cut, a write cut before its answer stopping the owner; it then stops the
// owner's intervals and the readers, commits a checkpoint through the last settled source, which
// acknowledges what it covers, hands back every delivery it does not cover (release,
// store.Owner.Release), so the next owner receives each at once, and takes the partition's
// liveness key out where it still names this owner, so another replica acquires the partition at
// once. While a recovery in place has not started its rebuild, its commit step answers ErrUndecided
// (CommitStep): it then hands back every delivery, keeps the liveness key and answers that error.
func (p *Partition) Drain(ctx context.Context) error {
	if p.passing != nil {
		cut := context.AfterFunc(ctx, p.Close)
		// The drain answers its commit's error, which the stop of an owner the pass stopped is too.
		_ = p.passed(p.running, <-p.passing)
		cut()
		p.passing = nil
	}
	p.Close()
	<-p.halted
	err := p.CommitStep(ctx)
	p.release()
	p.owner.Release()
	if err != nil {
		return err
	}
	return p.deleteLiveness(ctx)
}

// Release hands back deliveries and deletes this owner's liveness without committing progress,
// after its run has returned.
func (p *Partition) Release(ctx context.Context) error {
	p.Close()
	<-p.halted
	p.release()
	p.owner.Release()
	return p.deleteLiveness(ctx)
}

func (p *Partition) deleteLiveness(ctx context.Context) error {
	request := func() (context.Context, context.CancelFunc) {
		return p.clock.WithTimeout(ctx, store.LivenessRequestWait(p.cfg.LivenessEvery))
	}
	open, cancel := request()
	liveness, err := p.js.KeyValue(open, topology.FanoutLivenessBucket)
	cancel()
	if err != nil {
		return fmt.Errorf("scan: open %s: %w", topology.FanoutLivenessBucket, err)
	}
	get, cancel := request()
	entry, err := liveness.Get(get, store.LivenessKey(p.partition))
	cancel()
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("scan: read partition %d's liveness: %w", p.partition, err)
	}
	value, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](entry.Value())
	if err != nil || value.Holder != p.cfg.Holder || value.Term != p.owner.Term() {
		return nil
	}
	if err := p.cfg.mayServe(ctx); err != nil {
		return err
	}
	del, cancel := request()
	defer cancel()
	if err := liveness.Delete(del, store.LivenessKey(p.partition), jetstream.LastRevision(entry.Revision())); err != nil && !errors.Is(err, jetstream.ErrKeyRevisionMismatch) {
		return fmt.Errorf("scan: take partition %d's liveness out: %w", p.partition, err)
	}
	return nil
}

// Close stops the owner's intervals, the readers and any open rebuild's boundary read, joining the
// boundary read before it returns, and drains its retire route, answering no retire it holds. The
// owner then renews nothing, and its liveness key ages out.
func (p *Partition) Close() {
	p.haltOnce.Do(func() {
		p.halt()
		p.stopBoundary()
		if p.retireSub != nil {
			_ = p.retireSub.Drain()
		}
		if p.presence != nil {
			p.presence.Stop()
		}
		if p.positions != nil {
			p.positions.Stop()
		}
	})
}

func (p *Partition) watchBoundary(rebuild *store.Rebuilding) {
	p.boundary.Lock()
	closed := p.boundary.closed
	if !closed {
		p.boundary.rebuild = rebuild
	}
	p.boundary.Unlock()
	if closed && rebuild != nil {
		rebuild.Stop()
	}
}

func (p *Partition) stopBoundary() {
	p.boundary.Lock()
	p.boundary.closed = true
	rebuild := p.boundary.rebuild
	p.boundary.rebuild = nil
	p.boundary.Unlock()
	if rebuild != nil {
		rebuild.Stop()
	}
}

// stopped is the owner's stop, or ctx's error once ctx ended. At the owner's stop it hands back
// the deliveries since the last CommitStep (release); the owner's own stop hands back those it
// holds.
func (p *Partition) stopped(ctx context.Context) error {
	if p.owner != nil {
		if err := p.owner.Err(); err != nil {
			p.release()
			return err
		}
	}
	return ctx.Err()
}

// release hands back each delivery since the last CommitStep, with no acknowledgement
// (store.Delivery.Nak), so the partition's next owner receives it at once rather than after the
// durable's acknowledgement wait.
func (p *Partition) release() {
	for _, d := range p.deliveries {
		if err := d.delivery.Nak(); err != nil {
			p.log.Warn("a delivery could not be handed back; the durable delivers it again after its acknowledgement wait", "seq", d.seq, "error", err)
		}
	}
	p.deliveries = nil
}

func (p *Partition) checkpointEvery() time.Duration {
	return cmp.Or(p.cfg.CheckpointEvery, store.CheckpointEvery)
}

func (p *Partition) retryEvery() time.Duration { return cmp.Or(p.cfg.RetryEvery, DefaultRetryEvery) }

// decided is the last source the core took.
func (p *Partition) decided() uint64 {
	if p.held != nil {
		return p.held.src.Seq
	}
	if n := len(p.queue); n > 0 {
		return max(p.queue[n-1].src.Seq, p.settled)
	}
	return p.settled
}

// unsettled is how many decided sources the owner holds that are not settled: the queue's, and the
// one the core holds for a read.
func (p *Partition) unsettled() int {
	n := len(p.queue)
	if p.held != nil {
		n++
	}
	return n
}

func (p *Partition) batch() int { return cmp.Or(p.cfg.Batch, DefaultBatch) }

// uncommitted is how many sources the owner holds above its committed checkpoint (window).
func (p *Partition) uncommitted() int { return len(p.window) }

// room is how many more sources the owner may take: Config.Batch less the sources it holds above
// its committed checkpoint and those it has taken and not decided yet.
func (p *Partition) room() int { return p.batch() - p.uncommitted() - len(p.incoming) }

// decideNext decides the first source the owner has taken and not decided yet, which joins the
// window.
func (p *Partition) decideNext(ctx context.Context) error {
	src := p.incoming[0]
	p.incoming = p.incoming[1:]
	p.window = append(p.window, src.Seq)
	p.aboveCheckpoint.Set(len(p.window))
	if n := int64(len(p.window)); n > p.maxAboveCheckpoint.Load() {
		p.maxAboveCheckpoint.Store(n)
	}
	return p.decide(ctx, src)
}

// noteSettled marks when the owner first finds the first source of its window settled, and, with
// the window full, takes how long it has held it so into maxCommitLag (noteLag), so a window no
// commit passes counts too. A commit leaves the window only sources above the checkpoint, none of
// them settled, so the mark is found again for the next first source.
func (p *Partition) noteSettled() {
	if len(p.window) == 0 || p.window[0] > p.settled {
		return
	}
	now := p.clock.Now()
	if p.lowSettledAt.IsZero() {
		p.lowSettledAt = now
	}
	if len(p.window) >= p.batch() {
		p.noteLag(now)
	}
}

// noteLag takes how long the owner has held its full window, at now, since it found the window's
// first source settled into the longest it held one so (maxCommitLag).
func (p *Partition) noteLag(now time.Time) {
	if lag := int64(now.Sub(p.lowSettledAt)); lag > p.maxCommitLag.Load() {
		p.maxCommitLag.Store(lag)
	}
}

// commitDue reports whether the owner commits a checkpoint at once: its window is full and the
// first source in it is settled, so a commit passes that source and makes room.
func (p *Partition) commitDue() bool {
	return p.uncommitted() >= p.batch() && p.window[0] <= p.settled
}

// receive takes the partition's next sources. Where sources wait behind a gap whose read decided
// nothing, it pulls nothing: it waits until readAt, at most wait, and then reads the gap again
// (takeBehind). Otherwise it pulls up to batch deliveries of the partition's durable, waiting at
// most wait for the first and taking the rest the durable has ready at once, and takes each
// (take); a pull whose delivery leaves sources behind a gap takes no more. A pull that ends with
// no delivery is no error.
func (p *Partition) receive(ctx context.Context, batch int, wait time.Duration) error {
	if len(p.behind) > 0 {
		if err := p.clock.Sleep(ctx, min(p.readAt.Sub(p.clock.Now()), wait)); err != nil {
			return err
		}
		if p.clock.Now().Before(p.readAt) {
			return nil
		}
		return p.takeBehind(ctx)
	}
	if hold := p.cfg.BeforePull; hold != nil {
		if err := hold(ctx); err != nil {
			return err
		}
	}
	first, err := p.durable.Next(jetstream.FetchMaxWait(wait))
	switch {
	case errors.Is(err, nats.ErrTimeout) || errors.Is(err, jetstream.ErrNoMessages):
		return nil
	case err != nil:
		if stop := p.stopped(ctx); stop != nil {
			return stop
		}
		p.log.Warn("a pull of the partition's durable failed; the owner pulls again", "error", err)
		return p.clock.Sleep(ctx, p.retryEvery())
	}
	if err := p.take(ctx, first); err != nil || batch <= 1 || len(p.behind) > 0 {
		return err
	}
	rest, err := p.durable.FetchNoWait(batch - 1)
	if err != nil {
		if stop := p.stopped(ctx); stop != nil {
			return stop
		}
		p.log.Warn("a pull of the partition's durable failed; the owner pulls again", "error", err)
		return nil
	}
	for msg := range rest.Messages() {
		if err := p.take(ctx, msg); err != nil {
			return err
		}
	}
	if err := rest.Error(); err != nil && !errors.Is(err, jetstream.ErrNoMessages) {
		if stop := p.stopped(ctx); stop != nil {
			return stop
		}
		p.log.Warn("a pull of the partition's durable ended in an error; the owner pulls again", "error", err)
	}
	return nil
}

// take keeps msg, a delivery of the partition's durable, for the next CommitStep to hold, and takes
// its source after those a former owner's deliveries hold before it (takeBehind). A delivery of a
// source the partition has taken already, or keeps behind a gap, is a delivery again, and adds
// nothing else.
func (p *Partition) take(ctx context.Context, msg jetstream.Msg) error {
	meta, err := msg.Metadata()
	if err != nil {
		p.log.Warn("a delivery of the partition's durable carried no metadata", "subject", msg.Subject(), "error", err)
		return nil
	}
	seq := meta.Sequence.Stream
	p.deliveries = append(p.deliveries, delivery{seq: seq, delivery: store.Delivery{Ack: msg.Ack, Nak: msg.Nak}})
	if n := len(p.behind); seq <= p.seen || n > 0 && seq <= p.behind[n-1].Seq {
		return nil
	}
	if len(p.behind) == 0 && seq == p.seen+1 {
		p.incoming = append(p.incoming, p.sourceOf(seq, msg.Subject(), meta.Timestamp, msg.Headers(), msg.Data()))
		p.seen = seq
		return nil
	}
	p.behind = append(p.behind, p.sourceOf(seq, msg.Subject(), meta.Timestamp, msg.Headers(), msg.Data()))
	if len(p.behind) > 1 {
		return nil
	}
	return p.takeBehind(ctx)
}

// takeBehind takes each source behind, in order, each after the sources it skipped past the last
// sequence the partition took, which the owner reads from the stream directly
// (store.Owner.ReadSkipped). A read that decides nothing, or fails, takes the sources it read
// before the first sequence it could not decide, and leaves that source and those after it
// behind, to be read again a retry interval later (receive): the partition takes no later source
// meanwhile.
func (p *Partition) takeBehind(ctx context.Context) error {
	for len(p.behind) > 0 {
		src := p.behind[0]
		if src.Seq > p.seen+1 {
			skipped, through, err := p.owner.ReadSkipped(ctx, ">", p.seen, src.Seq)
			for _, raw := range skipped {
				p.incoming = append(p.incoming, p.sourceOf(raw.Sequence, raw.Subject, raw.Time, raw.Header, raw.Data))
			}
			p.seen = through
			if err != nil {
				if stop := p.stopped(ctx); stop != nil {
					return stop
				}
				p.log.Warn("the owner could not read the sources a delivery skipped; it reads them again a retry interval later", "after", p.seen, "before", src.Seq, "error", err)
				p.readAt = p.clock.Now().Add(p.retryEvery())
				return nil
			}
		}
		p.incoming = append(p.incoming, src)
		p.seen = src.Seq
		p.behind = p.behind[1:]
	}
	p.behind = nil
	return nil
}

// sourceOf is a stored message of ENVOY_NOTIFICATIONS as the core takes it.
func (p *Partition) sourceOf(seq uint64, subject string, storedAt time.Time, header nats.Header, data []byte) protocol.Source {
	return protocol.Source{StreamID: p.identity, Seq: seq, Subject: subject, StoredAt: storedAt, Header: header, Data: data}
}

// changesState reports whether a source of class may change the core's state other than its
// position: a context record, or an authority change or pass record.
func changesState(class protocol.Class) bool {
	switch class {
	case protocol.ClassContextRecord, protocol.ClassAuthorityChange, protocol.ClassAuthorityPass:
		return true
	}
	return false
}

func (p *Partition) decide(ctx context.Context, src protocol.Source) error {
	p.positionHydration(src)
	if p.cfg.Omit != nil && p.cfg.Omit(src.Subject, src.Seq) {
		p.enqueue(&owed{src: src})
		return nil
	}
	cls := protocol.Classify(src.Subject)
	marks := false
	if cls.Class == protocol.ClassContextRecord {
		if h := p.holds[cls.Session]; h != nil && !h.caughtUp {
			return p.decideHeldHead(ctx, src, cls, h)
		}
		ours := native.FanoutPartition(cls.Session, p.cfg.Partitions) == p.partition
		var known *protocol.ContextState
		if st, ok := p.core.Context(protocol.ContextKey{Session: cls.Session, Context: cls.Context}); ok {
			known = &st
		}
		rec, err := p.heads.Record(ctx, src, known)
		switch {
		case errors.Is(err, store.ErrHeadRefused):
			p.log.Warn("the head-record adapter refused a sourced head; the core applies nothing of it", "seq", src.Seq, "subject", src.Subject, "error", err)
		case err != nil:
			if stop := p.stopped(ctx); stop != nil {
				return stop
			}
			if ours {
				return p.holdHead(ctx, src, cls, nil, err)
			}
		case rec != nil:
			if ours {
				settled, step, err := p.settleHead(ctx, src, cls, known, rec)
				if err != nil {
					if stop := p.stopped(ctx); stop != nil {
						return stop
					}
					switch step {
					case headResolution:
						return p.holdHead(ctx, src, cls, rec, err)
					case headWitness:
						p.log.Warn("the owner could not write a registration's witness before it acts on its pair; the source is held and resolved again", "seq", src.Seq, "subject", src.Subject, "error", err)
						p.held = &heldSource{src: src, head: true}
						return nil
					case headConfirmation:
						p.log.Warn("the owner could not settle a registration's confirmation; the source is held and confirmed again on the same revision", "seq", src.Seq, "subject", src.Subject, "revision", rec.Revision, "error", err)
						p.held = &heldSource{src: src, head: true}
						return nil
					default:
						return err
					}
				}
				rec = settled
			}
			if rec != nil {
				src.Context = rec
				marks = rec.IsRegistration() || resolutionMarks(rec, known)
			}
		}
	}
	var before *snapshot
	if changesState(cls.Class) && (p.held != nil || len(p.queue) > 0 || p.controlHeld || marks || p.barrier(src.Seq)) {
		before = &snapshot{state: p.core.State(), presence: p.presenceAt}
	}
	src.ControlStreamID = p.control
	var result protocol.Result
	var err error
	if protocol.OnWriterLane(cls) {
		result, err = store.DecideLaneSource(ctx, store.LaneBlocks{Client: p.client}, p.core, src)
		if err != nil {
			if stop := p.stopped(ctx); stop != nil {
				return stop
			}
			p.log.Warn("the owner could not read again the header block of a source on a writer's lane; the source is held and read again", "seq", src.Seq, "subject", src.Subject, "error", err)
			p.held = &heldSource{src: src, head: true}
			return nil
		}
	} else if result, err = p.core.Step(src); err != nil {
		return err
	}
	p.countStored()
	if !p.rebuilding && result.Class == protocol.ClassSenderNotice && result.Unreadable != nil {
		p.refusedSenderNotices.Add(1)
	}
	p.report(src, result)
	if result.Pending != nil {
		p.held = &heldSource{src: src, before: before}
		return p.resolve(ctx)
	}
	p.enqueue(p.owedOf(src, result, before, nil))
	return nil
}

func (p *Partition) countStored() {
	if p.partition == 0 && !p.rebuilding {
		p.stored.Add(1)
	}
}

func resolutionMarks(rec *protocol.ContextRecord, known *protocol.ContextState) bool {
	r := rec.Resolution
	return r != nil && (r.Outcome != listenerwire.CatchupResolutionPair || r.Pair == nil || known == nil || r.Pair.Seq != known.Cut)
}

type headSettlement uint8

const (
	headResolution headSettlement = iota
	headWitness
	headConfirmation
)

func (p *Partition) settleHead(ctx context.Context, src protocol.Source, cls protocol.Classification, known *protocol.ContextState, rec *protocol.ContextRecord) (*protocol.ContextRecord, headSettlement, error) {
	if err := p.heads.Resolve(ctx, p.client, p.clock.Now, src, rec); err != nil {
		return rec, headResolution, err
	}
	if err := p.writeWitness(ctx, cls, *rec); err != nil {
		return rec, headWitness, err
	}
	if p.confirms(cls, known, *rec, src.Seq) {
		confirmed, err := p.owner.ConfirmRegistration(ctx, src, *rec, p.heads.Epoch())
		return confirmed, headConfirmation, err
	}
	return rec, headConfirmation, nil
}

func (p *Partition) confirms(cls protocol.Classification, known *protocol.ContextState, rec protocol.ContextRecord, seq uint64) bool {
	if !rec.IsRegistration() || rec.Head.Registration.ContextRetirementPair != nil || rec.Head.Lost != "" || native.FanoutPartition(cls.Session, p.cfg.Partitions) != p.partition {
		return false
	}
	if r := rec.Resolution; r != nil && (r.Outcome != listenerwire.CatchupResolutionPair || r.Pair == nil || r.Pair.Seq != seq) {
		return false
	}
	var before protocol.ContextState
	if known != nil {
		before = *known
	}
	_, applied := protocol.ApplyHead(before, known != nil, rec, seq)
	return applied
}

func (p *Partition) writeWitness(ctx context.Context, cls protocol.Classification, rec protocol.ContextRecord) error {
	r := rec.Resolution
	if r == nil || r.Outcome != listenerwire.CatchupResolutionPair || r.Pair == nil || r.Row != 3 && r.Row != 4 {
		return nil
	}
	reg := rec.Head.Registration
	if reg.ContextRetirementPair == nil || reg.Witness != nil && reg.Witness.ContextRetirementPair == *r.Pair {
		return nil
	}
	attempt, err := p.owner.HeadAttempt()
	if err != nil {
		return err
	}
	key, err := attempt.ReadHead(ctx, cls.Session, cls.Context)
	if err != nil {
		return err
	}
	if key.Head == nil || key.Head.Lost != "" || key.Head.Registration.ID != reg.ID || key.Head.Registration.ContextRetirementPair == nil {
		return nil
	}
	if w := key.Head.Registration.Witness; w != nil && w.ContextRetirementPair == *r.Pair {
		return nil
	}
	return attempt.WriteWitness(ctx, key, *r.Pair)
}

// owedOf is what result, src's, owes: its copies and markers, in order, but a held session's,
// which its hold writes again (sessionHold), and the wakes it owes once they are stored. A
// retirement request is no part of this arm: the core's decision that one is owed is all it builds.
func (p *Partition) owedOf(src protocol.Source, result protocol.Result, before *snapshot, backfill *store.Backfill) *owed {
	o := &owed{src: src, before: before, backfill: backfill}
	for _, w := range result.Writes {
		switch w.Kind {
		case protocol.WriteCopy, protocol.WriteMarker:
			if p.heldFor(w.Session) {
				o.backfill = nil
				continue
			}
			o.writes = append(o.writes, w)
		case protocol.WriteWake:
			o.wakes = append(o.wakes, w)
		}
	}
	if o.backfill != nil {
		o.writer, o.writerStart = listenerwire.FanoutWriterKindBackfill, src.Position()
	}
	return o
}

// report hands Config.OnDecided result, the core's decision of src.
func (p *Partition) report(src protocol.Source, result protocol.Result) {
	if p.cfg.OnDecided == nil {
		return
	}
	d := Decision{Arm: ArmScan, Partition: p.partition, Seq: src.Seq, Subject: src.Subject, Family: result.Class, Withheld: result.Withheld}
	if p.routed {
		d.Arm = ArmRouter
	}
	for _, w := range result.Writes {
		if key := (protocol.ContextKey{Session: w.Session, Context: w.Context}); w.Kind == protocol.WriteCopy && !slices.Contains(d.Recipients, key) {
			d.Recipients = append(d.Recipients, key)
		}
	}
	switch {
	case result.Pending != nil:
		d.Decision, d.Reason = DecisionHeld, string(result.Pending.Kind)
	case len(d.Recipients) > 0:
		d.Decision = DecisionCopied
	case len(result.Withheld) > 0:
		reasons := make([]string, len(result.Withheld))
		for i, w := range result.Withheld {
			reasons[i] = string(w.Reason)
		}
		slices.Sort(reasons)
		d.Decision, d.Reason = DecisionWithheld, strings.Join(slices.Compact(reasons), ",")
	default:
		d.Decision = DecisionNone
		switch {
		case result.AgentInput != "":
			d.Reason = result.AgentInput
		case result.Unreadable != nil:
			d.Reason = result.Unreadable.Error()
		case result.Class == protocol.ClassUnroutable:
			d.Reason = protocol.Classify(src.Subject).Reason
		}
	}
	p.cfg.OnDecided(d)
}

// enqueue queues o behind the decided sources, or, with none unsettled before it, nothing to store
// and no pending view holding the checkpoint below it, settles it at once.
func (p *Partition) enqueue(o *owed) {
	if len(p.queue) == 0 && len(o.writes) == 0 && p.settles(o.src.Seq) {
		p.settled = o.src.Seq
		return
	}
	p.queue = append(p.queue, o)
}

// resolve reads what the core holds its source for, and resumes the core with it: for a held
// repository event, the first pass record after it, the index that pass names and the record it
// names (store.Owner.ReadPass), or a registration's backfill through the backfill executor
// (store.Backfill). Where the read finds no pass record yet, the source stays held, and the next
// turn reads again.
func (p *Partition) resolve(ctx context.Context) error {
	h := p.held
	if h.head {
		p.held = nil
		return p.decide(ctx, h.src)
	}
	result, done, err := p.readFor(ctx, p.core, h)
	if err != nil || !done {
		return err
	}
	p.held = nil
	p.report(h.src, result)
	p.enqueue(p.owedOf(h.src, result, h.before, h.backfill))
	return nil
}

func (p *Partition) readFor(ctx context.Context, core *protocol.Partition, h *heldSource) (protocol.Result, bool, error) {
	pending := core.Pending()
	if pending == nil {
		return protocol.Result{}, false, errors.New("scan: the core holds no source, though the arm holds one")
	}
	var result protocol.Result
	switch pending.Kind {
	case protocol.PendingPass:
		read, err := p.owner.ReadPass(ctx, *pending)
		if err != nil {
			if stop := p.stopped(ctx); stop != nil {
				return protocol.Result{}, false, stop
			}
			p.log.Warn("the owner could not read the authority after a held source; it reads again", "seq", pending.Source.Seq, "error", err)
			return protocol.Result{}, false, nil
		}
		if result, err = core.Resume(read); err != nil {
			return protocol.Result{}, false, err
		}
	case protocol.PendingBackfill, protocol.PendingBackfillAuthority:
		if h.backfill == nil {
			bf, err := p.owner.Backfill(core)
			if err != nil {
				return protocol.Result{}, false, err
			}
			h.backfill = bf
		}
		var err error
		if result, err = h.backfill.Resume(ctx); err != nil {
			if stop := p.stopped(ctx); stop != nil {
				return protocol.Result{}, false, stop
			}
			p.log.Warn("the owner could not read a registration's backfill; it reads again", "seq", pending.Source.Seq, "error", err)
			return protocol.Result{}, false, nil
		}
	default:
		return protocol.Result{}, false, fmt.Errorf("scan: the core holds a source for a %s read, which this arm makes none of", pending.Kind)
	}
	return result, result.Pending == nil, nil
}

// drain stores what the queue owes, in source order. A source whose write is refused, by a full
// stream among the causes, is unsettled, and holds the partition: no write of a later source is
// stored until it settles. A control write partition 0 could not store holds every source past
// controlAfter the same way. An unsettled source's writes are stored again from retryAt. The
// settled sources at the queue's head leave it, and the last of them is the partition's settled
// source, but none at or past the mark of a pending view (SetPending) until the window is full.
func (p *Partition) drain(ctx context.Context) error {
	if n := int64(p.unsettled()); n > p.maxUnsettled.Load() {
		p.maxUnsettled.Store(n)
	}
	retry := !p.clock.Now().Before(p.retryAt)
	for _, o := range p.queue {
		if p.controlHeld && o.src.Seq > p.controlAfter || o.refusal != nil && !retry {
			break
		}
		if err := p.store(ctx, o); err != nil {
			return err
		}
		if !o.settled() {
			break
		}
	}
	for len(p.queue) > 0 && p.queue[0].settled() && p.settles(p.queue[0].src.Seq) {
		p.settled = p.queue[0].src.Seq
		p.queue[0] = nil
		p.queue = p.queue[1:]
	}
	return nil
}

// store stores o's writes from the first unstored one, in order, until one fails: a refusal by the
// stream, a full one among the causes, or any error but the owner's stop or ctx's end, leaves o
// unsettled under its copy ids, to be stored again from retryAt. Once every write is stored, it
// sends the wakes o owes; a wake ENVOY_NOTIFICATIONS does not store is kept in its session's wake
// key, which the state batch that passes o's source writes, and sent again on its own.
func (p *Partition) store(ctx context.Context, o *owed) error {
	for o.stored < len(o.writes)+len(o.markers) {
		var err error
		switch {
		case o.backfill != nil:
			var seqs []uint64
			seqs, err = o.backfill.Store(ctx, p.cw)
			for i, seq := range seqs {
				p.noteWriter(o, o.writes[o.stored+i], seq)
			}
			o.stored += len(seqs)
		case o.stored >= len(o.writes):
			if _, err = p.cw.StoreMarker(ctx, o.markers[o.stored-len(o.writes)]); err == nil {
				o.stored++
			}
		default:
			var seq uint64
			if seq, err = p.cw.Store(ctx, o.writes[o.stored], o.src); err == nil {
				p.noteWriter(o, o.writes[o.stored], seq)
				o.stored++
			}
		}
		if err != nil {
			if stop := p.stopped(ctx); stop != nil {
				return stop
			}
			if o.refusal == nil {
				p.log.Info("a write of a source was refused; the source waits unsettled under its copy id", "seq", o.src.Seq, "error", err)
			}
			o.refusal = err
			p.retryAt = p.clock.Now().Add(p.retryEvery())
			return nil
		}
		p.cleanUpFence(ctx)
	}
	o.refusal = nil
	return p.wake(ctx, o)
}

// cleanUpFence starts, once the term's first copy is stored, the owner's delete of the
// mailbox-fence version its takeover replaced, beside the partition's steps: that delete's wait
// never delays the first copy. The cleanup ends with ctx, the run of the step that stored the copy,
// with the partition's intervals (Close), or at the owner's stop: an arm that stops without a drain
// closes no partition.
func (p *Partition) cleanUpFence(ctx context.Context) {
	if p.cleaning {
		return
	}
	p.cleaning = true
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(p.running, cancel)
	go func() {
		defer stop()
		defer cancel()
		_ = p.owner.CleanUpFence(ctx)
	}()
}

// checkpointState is where the next checkpoint goes, the last source before the first unsettled
// one or the one the core holds, and the core's state as of that source with the presence reader's
// position it holds: the state before the first source after it that may have changed it, or the
// core's state where none did.
func (p *Partition) checkpointState() (uint64, snapshot) {
	for _, o := range p.queue {
		if o.before != nil {
			return p.settled, *o.before
		}
	}
	if p.held != nil && p.held.before != nil {
		return p.settled, *p.held.before
	}
	return p.settled, snapshot{state: p.core.State(), presence: p.presenceAt}
}
