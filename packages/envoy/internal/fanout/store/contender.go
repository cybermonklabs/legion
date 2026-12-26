package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Config is what a partition's contender, and the owner it becomes, run with.
type Config struct {
	// Partition is the partition contended for, and Holder the replica that contends, by its pod
	// name, which every record of its term names.
	Partition uint32
	Holder    string
	// Partitions is the replica's configured partition count written into newly created floor
	// checkpoints; 0 omits the field for callers that do not set it.
	Partitions uint32
	// RecipientCursor enables production's recipient checkpoints; NonceBatch bounds live nonce pressure.
	RecipientCursor bool
	NonceBatch int
	// CheckpointEvery, LivenessEvery and FenceRefreshEvery are the owner's intervals (Run), each 0
	// for the constant of the same name or a duration above 0.
	CheckpointEvery, LivenessEvery, FenceRefreshEvery time.Duration
	// RetirementResendEvery is the minimum interval between retirement retries; zero keeps RetirementResolveEvery.
	RetirementResendEvery time.Duration
	// Clock is the clock Run's intervals and the retries of store's own waits run on; nil is
	// clock.Real.
	Clock clock.Clock
	// Logger takes what a contender or an owner reports and does not stop for: a liveness renewal
	// that failed, an attempt to delete a replaced mailbox-fence version that failed
	// (Owner.CleanUpFence, RefreshFences), and a fence store refused for room, with the alert of a
	// refresh refused for a day; nil is slog.Default.
	Logger *slog.Logger
	// ClockSkew is the replica's reading of its clock against the NATS servers', which each of its
	// contenders and owners shares: their STREAM.INFO reads are its readings, and the owner's
	// writes hold while it is past contracts.ClockSkewBound (ClockSkew.Held); nil for one of the
	// contender's own.
	ClockSkew *ClockSkew
	// ValidationClaims are the replica's checks of validation records, which each of its contenders
	// and owners shares, so each record is checked once in the replica; nil for one of the
	// contender's own.
	ValidationClaims *ValidationClaims
	// Pinned is the replica's pinned connection, which each of its owners shares: an owner confirms
	// each registration on it (Owner.ConfirmRegistration), and confirms none without it.
	Pinned *PinnedClient
	// AfterOwnerKey, which only a test sets, runs right after the contender's write of the owner
	// key, with its partition, before any read the takeover makes after that write.
	AfterOwnerKey func(ctx context.Context, partition uint32) error
	// Unreadable counts each subject the reads of the expect-empty guard (bus.ReadSubjectMessage)
	// find listed and unreadable, under writer guardWriter: the replica's
	// envoy_unreadable_subject_total (bus.RegisterUnreadableSubjects). nil counts nothing.
	Unreadable *metrics.Counter
	// Serving reports whether the connected hub permits fan-out to act; nil leaves the gate unchecked.
	Serving func(context.Context) error
}

// guardWriter is the writer every read of the expect-empty guard fan-out makes is counted under
// (bus.ReadSubjectMessage, bus.CreateIfAbsent).
const guardWriter = "fanout"

// RegisterUnreadableSeries exports unreadable's series of each stream fan-out's guard reads, under
// writer guardWriter, at 0 until its first count (bus.JetStreamAPI.RegisterUnreadableSeries):
// envoy_fanout's stream, ENVOY_NOTIFICATIONS, ENVOY_MAILBOXES and ENVOY_CONTROL. A replica calls it
// at its start, before it contends for anything, and each contender again at its own.
func RegisterUnreadableSeries(unreadable *metrics.Counter) {
	api := bus.JetStreamAPI{Unreadable: unreadable}
	for _, stream := range []string{stateStream, bus.Stream, native.MailboxStream, topology.ControlStream} {
		api.RegisterUnreadableSeries(stream, guardWriter)
	}
}

// maxAttempts is how often a contender writes a key or a fence version again after the stream
// refused it because the key or subject moved since the contender's read, each time reading
// again first.
const maxAttempts = 5

// stateStream is envoy_fanout's stream, of which the owner revision is a sequence.
const stateStream = "KV_" + topology.FanoutStateBucket

// stateSubject is key's subject in envoy_fanout.
func stateSubject(key string) string { return "$KV." + topology.FanoutStateBucket + "." + key }

// livenessStream is the liveness bucket's stream, of which a renewal's revision is a sequence.
const livenessStream = "KV_" + topology.FanoutLivenessBucket

// livenessSubject is key's subject in the liveness bucket.
func livenessSubject(key string) string { return "$KV." + topology.FanoutLivenessBucket + "." + key }

// handles are the JetStream of a storage connection, a client on that same connection for the
// leader-answered reads and the fenced writes of single subjects (bus.Client.LastBySubject,
// NextBySubject, PublishIfLastSubjectSequence), the expect-empty guard's reach on that same
// connection (bus.ReadSubjectMessage, bus.CreateIfAbsent), the buckets an owner writes, and the
// replica's ClockSkew, which takes a reading from each STREAM.INFO read through status.
type handles struct {
	js       jetstream.JetStream
	client   *bus.Client
	api      bus.JetStreamAPI
	state    jetstream.KeyValue
	liveness jetstream.KeyValue
	skew     *ClockSkew
	serving  func(context.Context) error
}

// open opens the handles on conn, and exports the guard's series of each stream fan-out writes at
// 0 (RegisterUnreadableSeries).
func open(ctx context.Context, conn *nats.Conn, skew *ClockSkew, unreadable *metrics.Counter, serving func(context.Context) error) (handles, error) {
	js, err := jetstream.New(conn)
	if err != nil {
		return handles{}, fmt.Errorf("store: open JetStream: %w", err)
	}
	var state, liveness jetstream.KeyValue
	var stateErr, livenessErr error
	var opens sync.WaitGroup
	ctx, cancel := context.WithTimeout(ctx, OpenRequestWait)
	defer cancel()
	opens.Go(func() { state, stateErr = js.KeyValue(ctx, topology.FanoutStateBucket) })
	opens.Go(func() { liveness, livenessErr = js.KeyValue(ctx, topology.FanoutLivenessBucket) })
	opens.Wait()
	if stateErr != nil {
		return handles{}, fmt.Errorf("store: open %s: %w", topology.FanoutStateBucket, stateErr)
	}
	if livenessErr != nil {
		return handles{}, fmt.Errorf("store: open %s: %w", topology.FanoutLivenessBucket, livenessErr)
	}
	RegisterUnreadableSeries(unreadable)
	api := bus.JetStreamAPI{Requests: conn, Unreadable: unreadable}
	return handles{js: js, client: StorageClient(conn), api: api, state: state, liveness: liveness, skew: skew, serving: serving}, nil
}

// status is stream's state at its leader under filter (bus.Client.StreamStatus), a reading of the
// replica's ClockSkew.
func (h handles) status(ctx context.Context, stream, filter string) (bus.StreamStatus, error) {
	return h.skew.Read(ctx, h.client, stream, filter)
}

func (h handles) mayServe(ctx context.Context) error {
	if h.serving == nil {
		return nil
	}
	return h.serving(ctx)
}

// copyFenceOf and mailboxFenceOf are partition's two fences, at no sequence. The router slot's copy
// fence is notifications.envoy.fanout.owner.router, and it has no mailbox fence: a Fence with no
// subject, which install leaves alone.
func copyFenceOf(partition uint32) Fence {
	if partition == listenerwire.RouterSlot {
		return Fence{Stream: bus.Stream, Subject: native.CopyFencePrefix + listenerwire.PartitionToken(partition)}
	}
	return Fence{Stream: bus.Stream, Subject: native.CopyFenceSubject(uint64(partition))}
}

func mailboxFenceOf(partition uint32) Fence {
	if partition == listenerwire.RouterSlot {
		return Fence{}
	}
	return Fence{Stream: native.MailboxStream, Subject: native.MailboxFenceSubject(uint64(partition))}
}

// controlFenceOf is partition's control fence, at no sequence: ControlFenceSubject in
// ENVOY_CONTROL for partition 0, and a Fence with no subject, which install leaves alone, for every
// other partition and the router slot, which hold none.
func controlFenceOf(partition uint32) Fence {
	if partition != 0 {
		return Fence{}
	}
	return Fence{Stream: topology.ControlStream, Subject: ControlFenceSubject}
}

// fencesOf are the fences partition holds: the copy fence, a partition's mailbox fence, and
// partition 0's control fence.
func fencesOf(partition uint32) []Fence {
	switch partition {
	case listenerwire.RouterSlot:
		return []Fence{copyFenceOf(partition)}
	case 0:
		return []Fence{copyFenceOf(partition), mailboxFenceOf(partition), controlFenceOf(partition)}
	}
	return []Fence{copyFenceOf(partition), mailboxFenceOf(partition)}
}

// Contender is one replica's acquisition of a partition, in its ordered steps: TakeOwnerKey; then
// InstallCopyFence, InstallMailboxFence and, for partition 0, InstallControlFence; then Activate,
// after which the owner's arm recovers the partition's state and checkpoint and processes from the
// checkpoint. A step that fails leaves the earlier ones as they stand. Each step is judged on its
// own: a contender a higher term superseded is refused at a fence install that finds that term's
// version, and at its activation, which finds the owner key moved. A takeover of an owner key in
// the phase damaged writes each step in that phase, the owner key with the damage it records, so a
// crash at any step leaves the stop in the key for the next contender, and its owner holds the slot
// until the damage ends (Owner.HoldDamaged).
type Contender struct {
	cfg Config
	h   handles
	// record and revision are the owner key's value this contender wrote at step 1, and the
	// revision it was stored at; 0 before step 1.
	record   listenerwire.FanoutOwner
	revision uint64
	// copySeq, mailboxSeq and controlSeq are the sequences of this term's fence versions; 0 before
	// each is installed. replaced is the mailbox-fence version the install of mailboxSeq replaced, 0
	// for none, which the owner deletes after the partition's first copy (Owner.CleanUpFence).
	copySeq, mailboxSeq, controlSeq, replaced uint64
	// deletes is the delete budget every install shares.
	deletes                                deleteBudget
	stateRead                              *takeoverRead
	stateIdentity                          string
	openingCheckpoint                      storedCheckpoint
	openingNotifications, openingMailboxes bus.StreamStatus
}

// NewContender is cfg's contender on conn, a connection as fan-out's storage user.
func NewContender(ctx context.Context, conn *nats.Conn, cfg Config) (*Contender, error) {
	if cfg.ClockSkew == nil {
		cfg.ClockSkew = NewClockSkew(logger(cfg))
	}
	if cfg.ValidationClaims == nil {
		cfg.ValidationClaims = &ValidationClaims{}
	}
	h, err := open(ctx, conn, cfg.ClockSkew, cfg.Unreadable, cfg.Serving)
	if err != nil {
		return nil, err
	}
	return &Contender{cfg: cfg, h: h}, nil
}

// Acquire acquires cfg's partition on conn in every step and returns its owner. The router slot
// takes the same steps but the mailbox fence's, which it does not hold, and only partition 0 takes
// the control fence's.
func Acquire(ctx context.Context, conn *nats.Conn, cfg Config) (*Owner, error) {
	return acquire(ctx, conn, cfg, false)
}

// AcquireIfFree is Acquire for a replica that read the slot's liveness key with no value: its
// step 1 is TakeOwnerKeyIfFree.
func AcquireIfFree(ctx context.Context, conn *nats.Conn, cfg Config) (*Owner, error) {
	return acquire(ctx, conn, cfg, true)
}

func acquire(ctx context.Context, conn *nats.Conn, cfg Config, ifFree bool) (*Owner, error) {
	c, err := NewContender(ctx, conn, cfg)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if err := c.takeOwnerKey(ctx, ifFree); err != nil {
		return nil, err
	}
	if err := c.InstallCopyFence(ctx); err != nil {
		return nil, err
	}
	if cfg.Partition != listenerwire.RouterSlot {
		if err := c.InstallMailboxFence(ctx); err != nil {
			return nil, err
		}
	}
	if cfg.Partition == 0 {
		if err := c.InstallControlFence(ctx); err != nil {
			return nil, err
		}
	}
	return c.Activate(ctx)
}

// Term is the term the contender took at step 1; 0 before.
func (c *Contender) Term() uint64 { return c.record.Term }

// ErrCopyFenceStored marks the error of an acquisition step that failed once its contender had
// stored its copy fence's version (Contender.CopyFenceStored): the acquisition made no owner, and
// the version stays in ENVOY_NOTIFICATIONS until the stream's age. An arm waits before it attempts
// such a slot again (scan.AcquisitionRetries); a step that failed before that store carries no
// mark.
var ErrCopyFenceStored = errors.New("the acquisition stored its copy fence and made no owner")

// CopyFenceStored reports whether the contender has stored its copy fence's version
// (InstallCopyFence): each step that fails from then on answers ErrCopyFenceStored.
func (c *Contender) CopyFenceStored() bool { return c.copySeq != 0 }

func (c *Contender) failed(err error) error {
	if err == nil || !c.CopyFenceStored() {
		return err
	}
	return fmt.Errorf("%w: %w", ErrCopyFenceStored, err)
}

// TakeOwnerKey is step 1: it writes the owner key at one term above the highest of the term the
// key holds and the terms the current versions of both fences name, each read at its stream's
// leader, phase acquiring and no fence installed, by compare-and-set on the revision it read, or
// creates the key where it holds no value (createKey): the partition never had an owner, or the
// key's last message is a delete or purge marker. The key is read at envoy_fanout's leader
// (bus.ReadSubjectMessage), so the revision the write names is the key's last there. A restore of
// envoy_fanout can take the owner key back below a later takeover's term, which the fences, in the
// other streams, keep: a term above the key's alone would be refused at both installs, and the
// partition would stay unowned. Another contender may write the key between the read and the
// write, which refuses the write, and TakeOwnerKey reads and writes again, maxAttempts times in
// all, each time at a term it reads again. Each write waits takeoverRequestWait for its answer; an
// attempt with none, which may have stored, is attempted again the same way. A refusal while
// another write of the key is still being applied, a stopped owner's last write still in Raft,
// proves no other value (writeInProcess): within the same attempt the contender waits retryEvery
// and reads and writes again, for at most takeoverRequestWait. Past maxAttempts it answers
// ErrSuperseded where the last attempt was refused for a moved key, and ErrWriteUnavailable where
// it ended with no answer or a write still in process. A record of the key that envoy_fanout's
// leader lists and cannot read, at that read or at the create's, writes nothing and answers
// ErrKeyUnavailable, which leaves the partition to a later attempt and loses nothing. A key in the
// phase damaged it writes in that phase, with the damage the key records, in place of acquiring.
func (c *Contender) TakeOwnerKey(ctx context.Context) error { return c.takeOwnerKey(ctx, false) }

// TakeOwnerKeyIfFree is TakeOwnerKey for a replica that read the partition's liveness key with no
// value: its first attempt checks the key again (livenessFree) while it reads the owner key and
// both fences. Each later write checks liveness after reading the current owner and fences, since
// an owner may have become live since the earlier write. A live owner refuses it (ErrLiveOwner).
func (c *Contender) TakeOwnerKeyIfFree(ctx context.Context) error { return c.takeOwnerKey(ctx, true) }

func (c *Contender) takeOwnerKey(ctx context.Context, ifFree bool) error {
	if c.revision != 0 {
		return fmt.Errorf("store: partition %d's contender took the owner key already, at term %d", c.cfg.Partition, c.record.Term)
	}
	if err := c.h.mayServe(ctx); err != nil {
		return err
	}
	key := OwnerKey(c.cfg.Partition)
	var free chan error
	if ifFree {
		free = make(chan error, 1)
		go func() { free <- c.livenessFree(ctx) }()
	}
	var moved, unanswered error
	attemptedWrite := false
	attemptAt := c.clock().Now()
	for attempt := 0; attempt < maxAttempts; {
		var current listenerwire.FanoutOwner
		var revision uint64
		var ownerRead bus.SubjectMessageRead
		var ownerErr error
		fences := fencesOf(c.cfg.Partition)
		versions := make([]*fenceVersion, len(fences))
		errs := make([]error, len(fences)+4)
		var stateStatus bus.StreamStatus
		var reads sync.WaitGroup
		reads.Go(func() {
			ownerRead, ownerErr = readGuarded(ctx, c.h.api, stateStream, stateSubject(key))
		})
		for i, f := range fences {
			reads.Go(func() { versions[i], errs[i] = currentVersion(ctx, c.h, logger(c.cfg), f) })
		}
		base := len(fences)
		reads.Go(func() {
			c.openingCheckpoint, errs[base] = readCheckpoint(ctx, c.h, logger(c.cfg), c.cfg.Partition)
		})
		reads.Go(func() { c.openingNotifications, errs[base+1] = c.h.status(ctx, bus.Stream, "") })
		reads.Go(func() { c.openingMailboxes, errs[base+2] = c.h.status(ctx, native.MailboxStream, "") })
		reads.Go(func() { stateStatus, errs[base+3] = c.h.status(ctx, stateStream, "") })
		reads.Wait()
		if err := errors.Join(errs...); err != nil {
			return err
		}
		c.stateIdentity = stateStatus.ID
		err := ownerErr
		switch {
		case errors.Is(err, bus.ErrUnreadableSubject):
			return keyUnavailable(logger(c.cfg), stateStream, key, err)
		case err != nil:
			return fmt.Errorf("store: read partition %d's owner key: %w", c.cfg.Partition, err)
		case ownerRead.Read.Listed && !ownerRead.Read.Marker:
			if current, err = listenerwire.DecodeFanout[listenerwire.FanoutOwner](ownerRead.Message.Data); err != nil {
				return fmt.Errorf("store: partition %d's owner key at %d: %w", c.cfg.Partition, ownerRead.Read.Seq, err)
			}
			revision = ownerRead.Read.Seq
		}
		term := current.Term
		for _, version := range versions {
			if version != nil {
				term = max(term, version.fence.Term)
			}
		}
		if free != nil {
			if err := <-free; err != nil {
				return err
			}
			free = nil
		} else if ifFree && attemptedWrite {
			if err := c.livenessFree(ctx); err != nil {
				return err
			}
		}
		record := listenerwire.FanoutOwner{
			Term:    term + 1,
			Holder:  c.cfg.Holder,
			Phase:   listenerwire.FanoutPhaseAcquiring,
			Unknown: current.Unknown,
		}
		if current.Phase == listenerwire.FanoutPhaseDamaged {
			record.Phase, record.Damaged = listenerwire.FanoutPhaseDamaged, current.Damaged
		}
		value, err := listenerwire.EncodeFanout(record)
		if err != nil {
			return err
		}
		if err := c.h.mayServe(ctx); err != nil {
			return err
		}
		var written uint64
		write, cancel := context.WithTimeout(ctx, takeoverRequestWait)
		attemptedWrite = true
		if revision == 0 {
			written, err = c.createKey(write, key, value)
		} else {
			written, err = c.h.state.Update(write, key, value, revision)
		}
		cancel()
		var refused *jetstream.APIError
		switch {
		case err == nil:
			c.record, c.revision = record, written
			if hook := c.cfg.AfterOwnerKey; hook != nil {
				if err := hook(ctx, c.cfg.Partition); err != nil {
					return err
				}
			}
			// A created owner key rewrote the checkpoint it read; only an update keeps that read current.
			var opening *storedCheckpoint
			if revision != 0 {
				opening = &c.openingCheckpoint
			}
			c.startStateRead(ctx, opening)
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, bus.ErrUnreadableSubject):
			return keyUnavailable(logger(c.cfg), stateStream, key, err)
		case writeInProcess(err) && c.clock().Now().Sub(attemptAt) < takeoverRequestWait:
			if err := c.sleep(ctx); err != nil {
				return err
			}
			continue
		case writeInProcess(err), timedOut(err):
			moved, unanswered = nil, err
		case errors.Is(err, jetstream.ErrKeyRevisionMismatch), revision == 0 && (errors.Is(err, bus.ErrSubjectExists) || errors.As(err, &refused)):
			moved, unanswered = err, nil
		default:
			return fmt.Errorf("store: write partition %d's owner key at term %d: %w", c.cfg.Partition, record.Term, err)
		}
		attempt++
		attemptAt = c.clock().Now()
	}
	if unanswered != nil {
		return fmt.Errorf("store: partition %d's owner key was not written in %d attempts: %w: %w", c.cfg.Partition, maxAttempts, ErrWriteUnavailable, unanswered)
	}
	return fmt.Errorf("store: partition %d's owner key moved before each of %d writes: %w: %w", c.cfg.Partition, maxAttempts, ErrSuperseded, moved)
}

// createKey creates the partition's owner key with value, in one atomic batch with the partition's
// checkpoint (createOwnerKey), so every owner key a later term reads has a checkpoint beside it and
// a checkpoint read that answers none decides nothing (witnessCheckpoint); a crash leaves both or
// neither. Only this creation writes a checkpoint expecting none: an update of an existing owner
// key writes no checkpoint. Where a read at envoy_fanout's leader finds no checkpoint (readKey),
// the batch writes the initial one, the floor: before the first source ENVOY_NOTIFICATIONS holds,
// under its identity and ENVOY_MAILBOXES', each read at its stream's leader; where it finds one, a
// key's owner lost to a restore of envoy_fanout, the batch writes it again unchanged. The batch is
// made through the expect-empty guard (bus.CreateIfAbsent): the owner key's message expects the
// last sequence envoy_fanout's leader holds on the key, 0 or a delete or purge marker's, and over a
// value (bus.ErrSubjectExists) or a record the leader lists and cannot read
// (bus.ErrUnreadableSubject) nothing is written. A stale read is refused by the batch's
// conditions, and the caller reads and writes again.
func (c *Contender) createKey(ctx context.Context, key string, value []byte) (uint64, error) {
	read := c.openingCheckpoint
	var err error
	if read.value == nil {
		notifications, mailboxes := c.openingNotifications, c.openingMailboxes
		floor := notifications.FirstSequence
		if floor > 0 {
			floor--
		}
		checkpoint := listenerwire.FanoutCheckpoint{
			SourceStreamID: notifications.ID, SourceSeq: floor, MailboxStreamID: mailboxes.ID,
		}
		if c.cfg.Partitions > 0 {
			partitions := uint64(c.cfg.Partitions)
			checkpoint.Partitions = &partitions
		}
		if read.data, err = listenerwire.EncodeFanout(checkpoint); err != nil {
			return 0, err
		}
	}
	return bus.CreateIfAbsent(ctx, c.h.api, stateStream, stateSubject(key), guardWriter, func(ctx context.Context, ownerLast uint64) (uint64, error) {
		if err := c.h.mayServe(ctx); err != nil {
			return 0, err
		}
		return createOwnerKey(ctx, c.h, key, value, ownerLast, listenerwire.CheckpointKey(c.cfg.Partition), read.data, read.seq)
	})
}

// InstallCopyFence is the first half of step 2: it installs this term's copy fence,
// notifications.envoy.fanout.owner.<partition> in ENVOY_NOTIFICATIONS, which guards the owner's
// control records (install), and deletes no older version. A fence that holds a higher term's
// version refuses it.
func (c *Contender) InstallCopyFence(ctx context.Context) error {
	seq, _, err := c.install(ctx, copyFenceOf(c.cfg.Partition))
	if err != nil {
		return err
	}
	c.copySeq = seq
	return nil
}

// InstallMailboxFence is the second half of step 2: it installs this term's mailbox fence,
// notifications.envoy.mailbox.fence.<partition> in ENVOY_MAILBOXES, which guards the owner's copies
// and markers (install), deleting a crashed owner's leftover before its store. The version its
// store replaced stays until the owner's cleanup after the partition's first copy
// (Owner.CleanUpFence), so its delete never delays that copy. A fence that holds a higher term's
// version refuses it, and ENVOY_MAILBOXES under another identity than step 1's reads found, which a
// delete of a version reads first, stops it restored (ErrRestored).
func (c *Contender) InstallMailboxFence(ctx context.Context) error {
	if c.cfg.Partition == listenerwire.RouterSlot {
		return errors.New("store: the router holds no mailbox fence")
	}
	seq, replaced, err := c.install(ctx, mailboxFenceOf(c.cfg.Partition))
	if err != nil {
		return err
	}
	c.mailboxSeq, c.replaced = seq, replaced
	return nil
}

// InstallControlFence is the third part of step 2: for partition 0 it installs this term's control
// fence, ControlFenceSubject in ENVOY_CONTROL, which guards the owner's pass copies (install), as
// the copy fence is installed: its first version through the expect-empty guard, each later one by
// compare-and-set on the subject's last sequence, with no Nats-Msg-Id and no TTL, and no older
// version deleted, since each leaves ENVOY_CONTROL at the stream's age. So the fence stands before
// the owner processes anything, and nothing of the term is written to ENVOY_CONTROL before it. A
// fence that holds a higher term's version refuses it. Every other partition and the router slot
// hold no control fence, and install nothing.
func (c *Contender) InstallControlFence(ctx context.Context) error {
	seq, _, err := c.install(ctx, controlFenceOf(c.cfg.Partition))
	if err != nil {
		return err
	}
	c.controlSeq = seq
	return nil
}

// install installs this term's version of f (install), and where the stream refuses the store for
// room (refusedForRoom) reports it and installs again each retryEvery on the contender's clock
// until a store lands, so the contender activates only once every fence holds its versions.
func (c *Contender) install(ctx context.Context, f Fence) (uint64, uint64, error) {
	if c.revision == 0 {
		return 0, 0, fmt.Errorf("store: partition %d's contender installs %s before it takes the owner key", c.cfg.Partition, f.Subject)
	}
	version := listenerwire.FanoutFence{Term: c.record.Term, Holder: c.cfg.Holder, Phase: c.record.Phase}
	for refused := false; ; refused = true {
		seq, replaced, err := install(ctx, c.h, logger(c.cfg), c.clock(), f, c.openingMailboxes.ID, version, &c.deletes)
		if refusedForRoom(err) {
			if !refused {
				logger(c.cfg).Warn("a fence install was refused for room; the contender stores it again each retry interval and activates once every fence is installed",
					"partition", c.cfg.Partition, "term", c.record.Term, "fence", f.Subject, "stream", f.Stream, "error", err)
			}
			if err = c.sleep(ctx); err == nil {
				continue
			}
		}
		if err != nil {
			return 0, 0, c.failed(fmt.Errorf("store: install partition %d's fence %s at term %d: %w: %w", c.cfg.Partition, f.Subject, c.record.Term, ErrFenceWriteFailed, err))
		}
		return seq, replaced, nil
	}
}

// Activate is step 3: it joins the raw-state branch started after the owner key's CAS, takes its
// nonce keys, writes the owner key with every fence's sequence, active, or damaged with the damage
// step 1 read, which the owner then holds (Owner.HoldDamaged), and returns the owner. It therefore
// cannot admit or settle anything before every fence and the state branch finish.
func (c *Contender) Activate(ctx context.Context) (_ *Owner, err error) {
	defer func() { err = c.failed(err) }()
	refused := func(err error) (*Owner, error) {
		return nil, &StopError{Partition: c.cfg.Partition, Term: c.record.Term, Cause: ErrActivationRefused, Err: err}
	}
	if c.revision == 0 || c.copySeq == 0 || (c.mailboxSeq == 0 && c.cfg.Partition != listenerwire.RouterSlot) || (c.controlSeq == 0 && c.cfg.Partition == 0) {
		return refused(fmt.Errorf("the owner key (revision %d), the copy fence (at %d), the mailbox fence (at %d) and partition 0's control fence (at %d) are not all this term's",
			c.revision, c.copySeq, c.mailboxSeq, c.controlSeq))
	}
	if c.stateRead == nil {
		return refused(errors.New("no raw state read started"))
	}
	select {
	case <-ctx.Done():
		c.Close()
		return refused(ctx.Err())
	case <-c.stateRead.done:
	}
	if c.stateRead.err != nil {
		return refused(c.stateRead.err)
	}
	nonces, err := c.stateRead.nonces(c.cfg.Partition)
	if err != nil {
		return refused(err)
	}
	record := c.record
	if record.Phase != listenerwire.FanoutPhaseDamaged {
		record.Phase = listenerwire.FanoutPhaseActive
	}
	record.CopyFenceSeq, record.MailboxFenceSeq = c.copySeq, c.mailboxSeq
	if c.controlSeq != 0 {
		record.ControlFenceSeq = &c.controlSeq
	}
	value, err := listenerwire.EncodeFanout(record)
	if err != nil {
		return refused(err)
	}
	revision, err := writeOwnerRecord(ctx, c.h, logger(c.cfg), c.clock(), c.cfg.Partition, value, c.revision)
	if err != nil {
		return refused(fmt.Errorf("write the owner key %s at revision %d: %w", record.Phase, c.revision, err))
	}
	owner := newOwner(c.cfg, c.h, record, revision, nonces)
	owner.stateRead, owner.mailboxes = c.stateRead, c.openingMailboxes.ID
	if c.replaced != 0 {
		owner.owed = &owedDelete{replaced: c.replaced, stored: c.mailboxSeq}
	}
	if acquired := c.stateRead.checkpoint.value; acquired != nil {
		owner.unknown = acquired.Unknown
		owner.committedCheckpoint = c.stateRead.checkpoint.data
	}
	return owner, nil
}

func logger(cfg Config) *slog.Logger {
	return cmp.Or(cfg.Logger, slog.Default())
}
