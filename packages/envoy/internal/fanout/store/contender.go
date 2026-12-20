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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/softlimit"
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
	// CheckpointEvery, LivenessEvery and FenceRefreshEvery are the owner's intervals (Run), each 0
	// for the constant of the same name or a duration above 0.
	CheckpointEvery, LivenessEvery, FenceRefreshEvery time.Duration
	// Clock is the clock Run's intervals run on; nil is clock.Real.
	Clock clock.Clock
	// Logger takes what an owner reports and does not stop for: a liveness renewal that failed, and
	// a replaced fence version it could not delete, which the fence's next write deletes before it
	// stores; nil is slog.Default.
	Logger *slog.Logger
	// Mailboxes and Notifications are the soft-limit admission of ENVOY_MAILBOXES and of
	// ENVOY_NOTIFICATIONS: each the one declared writer of its stream that this contender, and the
	// owner it becomes, is (softlimit.Writer), which its caller makes for it and runs; both
	// required. Every write into either stream is admitted through its stream's writer first, as
	// its class says: each fence creation and replacement a settling write from the stream's
	// reserve, and each copy, marker and copy stored again under a nonce an ordinary write, but the
	// copy of a sender notice, which settles.
	Mailboxes, Notifications *softlimit.Writer
	// ClockSkew is the replica's reading of its clock against the NATS servers', which each of its
	// contenders and owners shares: their STREAM.INFO reads are its readings, and the owner's
	// writes hold while it is past contracts.ClockSkewBound (ClockSkew.Held); nil for one of the
	// contender's own.
	ClockSkew *ClockSkew
}

// check refuses a configuration whose admission of either stream is missing or is a writer of
// another stream, so no write of the owner goes unadmitted. The router slot writes nothing into
// ENVOY_MAILBOXES, so it needs no admission of that stream.
func (cfg Config) check() error {
	for _, admission := range []struct {
		name   string
		writer *softlimit.Writer
		stream string
	}{
		{"Mailboxes", cfg.Mailboxes, native.MailboxStream},
		{"Notifications", cfg.Notifications, bus.Stream},
	} {
		if admission.writer == nil && cfg.Partition == RouterSlot && admission.stream == native.MailboxStream {
			continue
		}
		if admission.writer == nil {
			return fmt.Errorf("store: %s's configuration has no %s admission of %s", slotName(cfg.Partition), admission.name, admission.stream)
		}
		if admission.writer.Stream() != admission.stream {
			return fmt.Errorf("store: %s's %s admission is a writer of %s, not %s", slotName(cfg.Partition), admission.name, admission.writer.Stream(), admission.stream)
		}
	}
	return nil
}

// admission is cfg's admission of stream: Mailboxes for ENVOY_MAILBOXES, Notifications for
// ENVOY_NOTIFICATIONS.
func (cfg Config) admission(stream string) *softlimit.Writer {
	if stream == native.MailboxStream {
		return cfg.Mailboxes
	}
	return cfg.Notifications
}

// maxAttempts is how often a contender writes a key or a fence version again after the stream
// refused it because the key or subject moved since the contender's read, each time reading
// again first.
const maxAttempts = 5

// stateStream is envoy_fanout's stream, of which the owner revision is a sequence.
const stateStream = "KV_" + topology.FanoutStateBucket

// stateSubject is key's subject in envoy_fanout.
func stateSubject(key string) string { return "$KV." + topology.FanoutStateBucket + "." + key }

// handles are the JetStream of a storage connection, a client on that same connection for the
// leader-answered reads and the fenced writes of single subjects (bus.Client.LastBySubject,
// NextBySubject, PublishIfLastSubjectSequence), the buckets an owner writes, and the replica's
// ClockSkew, which takes a reading from each STREAM.INFO read through status.
type handles struct {
	js       jetstream.JetStream
	client   *bus.Client
	state    jetstream.KeyValue
	liveness jetstream.KeyValue
	skew     *ClockSkew
}

func open(ctx context.Context, conn *nats.Conn, skew *ClockSkew) (handles, error) {
	js, err := jetstream.New(conn)
	if err != nil {
		return handles{}, fmt.Errorf("store: open JetStream: %w", err)
	}
	state, err := js.KeyValue(ctx, topology.FanoutStateBucket)
	if err != nil {
		return handles{}, fmt.Errorf("store: open %s: %w", topology.FanoutStateBucket, err)
	}
	liveness, err := js.KeyValue(ctx, topology.FanoutLivenessBucket)
	if err != nil {
		return handles{}, fmt.Errorf("store: open %s: %w", topology.FanoutLivenessBucket, err)
	}
	return handles{js: js, client: &bus.Client{Conn: conn}, state: state, liveness: liveness, skew: skew}, nil
}

// status is stream's state at its leader under filter (bus.Client.StreamStatus), a reading of the
// replica's ClockSkew.
func (h handles) status(ctx context.Context, stream, filter string) (bus.StreamStatus, error) {
	return h.skew.Read(ctx, h.client, stream, filter)
}

// copyFenceOf and mailboxFenceOf are partition's two fences, at no sequence. The router slot's copy
// fence is notifications.envoy.fanout.owner.router, and it has no mailbox fence: a Fence with no
// subject, which install leaves alone.
func copyFenceOf(partition uint32) Fence {
	if partition == RouterSlot {
		return Fence{Stream: bus.Stream, Subject: native.CopyFencePrefix + routerToken}
	}
	return Fence{Stream: bus.Stream, Subject: native.CopyFenceSubject(uint64(partition))}
}

func mailboxFenceOf(partition uint32) Fence {
	if partition == RouterSlot {
		return Fence{}
	}
	return Fence{Stream: native.MailboxStream, Subject: native.MailboxFenceSubject(uint64(partition))}
}

// fencesOf are the fences partition holds: the copy fence, and a partition's mailbox fence.
func fencesOf(partition uint32) []Fence {
	if partition == RouterSlot {
		return []Fence{copyFenceOf(partition)}
	}
	return []Fence{copyFenceOf(partition), mailboxFenceOf(partition)}
}

// Contender is one replica's acquisition of a partition, in its ordered steps: TakeOwnerKey; then
// InstallCopyFence and InstallMailboxFence; then Activate, after which the owner's arm recovers the
// partition's state and checkpoint and processes from the checkpoint. A step that fails leaves the
// earlier ones as they stand. Each step is judged on its own: a contender a higher term superseded
// is refused at a fence install that finds that term's version, and at its activation, which finds
// the owner key moved.
type Contender struct {
	cfg Config
	h   handles
	// record and revision are the owner key's value this contender wrote at step 1, and the
	// revision it was stored at; 0 before step 1.
	record   listenerwire.FanoutOwner
	revision uint64
	// copySeq and mailboxSeq are the sequences of this term's fence versions; 0 before each is
	// installed.
	copySeq, mailboxSeq uint64
	// deletes is the delete budget both installs share.
	deletes                                deleteBudget
	stateRead                              *takeoverRead
	stateIdentity                          string
	openingCheckpoint                      storedCheckpoint
	openingNotifications, openingMailboxes bus.StreamStatus
}

// NewContender is cfg's contender on conn, a connection as fan-out's storage user. A configuration
// with no admission of either stream refuses it.
func NewContender(ctx context.Context, conn *nats.Conn, cfg Config) (*Contender, error) {
	if err := cfg.check(); err != nil {
		return nil, err
	}
	if cfg.ClockSkew == nil {
		cfg.ClockSkew = NewClockSkew(logger(cfg))
	}
	h, err := open(ctx, conn, cfg.ClockSkew)
	if err != nil {
		return nil, err
	}
	return &Contender{cfg: cfg, h: h}, nil
}

// Acquire acquires cfg's partition on conn in every step and returns its owner. The router slot
// takes the same steps but the mailbox fence's, which it does not hold.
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
	if cfg.Partition != RouterSlot {
		if err := c.InstallMailboxFence(ctx); err != nil {
			return nil, err
		}
	}
	return c.Activate(ctx)
}

// Term is the term the contender took at step 1; 0 before.
func (c *Contender) Term() uint64 { return c.record.Term }

// TakeOwnerKey is step 1: it writes the owner key at one term above the highest of the term the
// key holds and the terms the current versions of both fences name, each read at its stream's
// leader, phase acquiring and no fence installed, by compare-and-set on the revision it read, or
// creates the key where the partition never had an owner (createKey). A restore of envoy_fanout
// can take the owner key back below a later takeover's term, which the fences, in the other
// streams, keep: a term above the key's alone would be refused at both installs, and the partition
// would stay unowned. A bucket read may be answered by a copy behind the key's last write, whose
// revision the write then names wrongly, and another contender may write the key between the read
// and the write: either refuses the write, and TakeOwnerKey reads and writes again, maxAttempts
// times in all, each time at a term it reads again.
func (c *Contender) TakeOwnerKey(ctx context.Context) error { return c.takeOwnerKey(ctx, false) }

// TakeOwnerKeyIfFree is TakeOwnerKey for a replica that read the partition's liveness key with no
// value: its first attempt checks the key again (livenessFree) while it reads the owner key and
// both fences, so the check goes out with those reads rather than before them, and it writes
// nothing unless the key holds no value. A live owner refuses it (ErrLiveOwner).
func (c *Contender) TakeOwnerKeyIfFree(ctx context.Context) error { return c.takeOwnerKey(ctx, true) }

func (c *Contender) takeOwnerKey(ctx context.Context, ifFree bool) error {
	if c.revision != 0 {
		return fmt.Errorf("store: partition %d's contender took the owner key already, at term %d", c.cfg.Partition, c.record.Term)
	}
	key := OwnerKey(c.cfg.Partition)
	var free chan error
	if ifFree {
		free = make(chan error, 1)
		go func() { free <- c.livenessFree(ctx) }()
	}
	var moved error
	for range maxAttempts {
		var current listenerwire.FanoutOwner
		var revision uint64
		var entry jetstream.KeyValueEntry
		var ownerErr error
		fences := fencesOf(c.cfg.Partition)
		versions := make([]*fenceVersion, len(fences))
		errs := make([]error, len(fences)+4)
		var stateStatus bus.StreamStatus
		var reads sync.WaitGroup
		reads.Go(func() { entry, ownerErr = c.h.state.Get(ctx, key) })
		for i, f := range fences {
			reads.Go(func() { versions[i], errs[i] = currentVersion(ctx, c.h.client, f) })
		}
		base := len(fences)
		reads.Go(func() {
			c.openingCheckpoint, errs[base] = readCheckpoint(ctx, c.h.client, logger(c.cfg), c.cfg.Partition)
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
		case errors.Is(err, jetstream.ErrKeyNotFound):
		case err != nil:
			return fmt.Errorf("store: read partition %d's owner key: %w", c.cfg.Partition, err)
		default:
			if current, err = listenerwire.DecodeFanout[listenerwire.FanoutOwner](entry.Value()); err != nil {
				return fmt.Errorf("store: partition %d's owner key at %d: %w", c.cfg.Partition, entry.Revision(), err)
			}
			revision = entry.Revision()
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
		}
		record := listenerwire.FanoutOwner{
			Term:    term + 1,
			Holder:  c.cfg.Holder,
			Phase:   listenerwire.FanoutPhaseAcquiring,
			Unknown: current.Unknown,
		}
		value, err := listenerwire.EncodeFanout(record)
		if err != nil {
			return err
		}
		var written uint64
		if revision == 0 {
			written, err = c.createKey(ctx, key, value)
		} else {
			written, err = c.h.state.Update(ctx, key, value, revision)
		}
		var refused *jetstream.APIError
		if errors.Is(err, jetstream.ErrKeyRevisionMismatch) || revision == 0 && errors.As(err, &refused) {
			moved = err
			continue
		}
		if err != nil {
			return fmt.Errorf("store: write partition %d's owner key at term %d: %w", c.cfg.Partition, record.Term, err)
		}
		c.record, c.revision = record, written
		// A created owner key rewrote the checkpoint it read; only an update keeps that read current.
		var opening *storedCheckpoint
		if revision != 0 {
			opening = &c.openingCheckpoint
		}
		c.startStateRead(ctx, opening)
		return nil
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
// key's owner lost to a restore of envoy_fanout, the batch writes it again unchanged. A stale read
// is refused by the batch's conditions, and the caller reads and writes again.
func (c *Contender) createKey(ctx context.Context, key string, value []byte) (uint64, error) {
	read := c.openingCheckpoint
	var err error
	if read.value == nil {
		notifications, mailboxes := c.openingNotifications, c.openingMailboxes
		floor := notifications.FirstSequence
		if floor > 0 {
			floor--
		}
		if read.data, err = listenerwire.EncodeFanout(listenerwire.FanoutCheckpoint{
			SourceStreamID: notifications.ID, SourceSeq: floor, MailboxStreamID: mailboxes.ID,
		}); err != nil {
			return 0, err
		}
	}
	return createOwnerKey(ctx, c.h.js, key, value, CheckpointKey(c.cfg.Partition), read.data, read.seq)
}

// InstallCopyFence is the first half of step 2: it installs this term's copy fence,
// notifications.envoy.fanout.owner.<partition> in ENVOY_NOTIFICATIONS, which guards the owner's
// control records (install), a settling write from that stream's reserve. A fence that holds a
// higher term's version refuses it.
func (c *Contender) InstallCopyFence(ctx context.Context) error {
	seq, err := c.install(ctx, copyFenceOf(c.cfg.Partition))
	if err != nil {
		return err
	}
	c.copySeq = seq
	return nil
}

// InstallMailboxFence is the second half of step 2: it installs this term's mailbox fence,
// notifications.envoy.mailbox.fence.<partition> in ENVOY_MAILBOXES, which guards the owner's copies
// and markers (install), a settling write from that stream's reserve. A fence that holds a higher
// term's version refuses it, and ENVOY_MAILBOXES under another identity than step 1's reads found,
// which a delete of a version reads first, stops it restored (ErrRestored).
func (c *Contender) InstallMailboxFence(ctx context.Context) error {
	if c.cfg.Partition == RouterSlot {
		return errors.New("store: the router holds no mailbox fence")
	}
	seq, err := c.install(ctx, mailboxFenceOf(c.cfg.Partition))
	if err != nil {
		return err
	}
	c.mailboxSeq = seq
	return nil
}

func (c *Contender) install(ctx context.Context, f Fence) (uint64, error) {
	if c.revision == 0 {
		return 0, fmt.Errorf("store: partition %d's contender installs %s before it takes the owner key", c.cfg.Partition, f.Subject)
	}
	version := listenerwire.FanoutFence{Term: c.record.Term, Holder: c.cfg.Holder, Phase: listenerwire.FanoutPhaseAcquiring}
	seq, err := install(ctx, c.h, f, c.openingMailboxes.ID, version, c.cfg.admission(f.Stream), &c.deletes, logger(c.cfg))
	if err != nil {
		return 0, fmt.Errorf("store: install partition %d's fence %s at term %d: %w: %w", c.cfg.Partition, f.Subject, c.record.Term, ErrFenceWriteFailed, err)
	}
	return seq, nil
}

// Activate is step 3: it joins the raw-state branch started after the owner key's CAS, takes its
// nonce keys, writes the owner key active with both fence sequences, and returns the owner. It
// therefore cannot admit or settle anything before both fences and the state branch finish.
func (c *Contender) Activate(ctx context.Context) (*Owner, error) {
	refused := func(err error) (*Owner, error) {
		return nil, &StopError{Partition: c.cfg.Partition, Term: c.record.Term, Cause: ErrActivationRefused, Err: err}
	}
	if c.revision == 0 || c.copySeq == 0 || (c.mailboxSeq == 0 && c.cfg.Partition != RouterSlot) {
		return refused(fmt.Errorf("the owner key (revision %d), the copy fence (at %d) and the mailbox fence (at %d) are not all this term's",
			c.revision, c.copySeq, c.mailboxSeq))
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
	record.Phase = listenerwire.FanoutPhaseActive
	record.CopyFenceSeq, record.MailboxFenceSeq = c.copySeq, c.mailboxSeq
	value, err := listenerwire.EncodeFanout(record)
	if err != nil {
		return refused(err)
	}
	revision, err := c.h.state.Update(ctx, OwnerKey(c.cfg.Partition), value, c.revision)
	if errors.Is(err, jetstream.ErrKeyRevisionMismatch) {
		return refused(fmt.Errorf("the owner key moved past revision %d: %w: %w", c.revision, ErrSuperseded, err))
	}
	if err != nil {
		return refused(fmt.Errorf("write the owner key active at revision %d: %w", c.revision, err))
	}
	owner := newOwner(c.cfg, c.h, record, revision, nonces)
	owner.stateRead, owner.mailboxes = c.stateRead, c.openingMailboxes.ID
	return owner, nil
}

func logger(cfg Config) *slog.Logger {
	return cmp.Or(cfg.Logger, slog.Default())
}
