// Package scan is fan-out's partition-scanning arm: each partition's owner reads every source of
// ENVOY_NOTIFICATIONS through one fixed durable of its own (Durable), and decides and copies the
// sources of its partition's sessions itself. A replica (Arm) contends for each partition no live
// owner holds, and runs each partition it acquires (Partition).
//
// # One partition's owner
//
// A partition's owner acquires the partition in the store's ordered steps (Contend, then the
// Acquisition's TakeOwnerKey, InstallCopyFence, InstallMailboxFence and Activate), with a
// soft-limit writer of each stream of its own: each partition owner is one declared writer of
// ENVOY_MAILBOXES and of ENVOY_NOTIFICATIONS (internal/softlimit). It then recovers: the copy
// writer reads where the partition's rebuild starts and ends (store.CopyWriter.Recover), the owner
// reads the partition's state from envoy_fanout as of its checkpoint, and the writer hands it each
// source of the rebuild (Partition.RebuildStep), the Partition being the rebuild's arm
// (store.RebuildArm); Start then opens its durable and readers. From then on it processes its
// durable's sources serially, in stream order, through the protocol core (protocol.Partition) and
// the store, admission included. A writer hold that comes with a restore has the live owner
// recover in place under its own term while both fences still name it (Partition.RecoverAfterHold),
// rebuilding to the source it had reached. The owner of partition 0 also runs the authority writer
// (store.AuthorityWriter), and counts each source once in the stored series (Arm.Stored). Each owner
// runs its presence and positions readers, each through the partition's provisioned reader durable
// (ReaderDurable) reset to the position its checkpoint names, the backfill executor and its absence
// checks, which request the retirement of each context absent past the limit. No owner keeps a
// connection, consumer or durable for any recipient: one storage connection serves every partition
// of a replica, and one durable on ENVOY_NOTIFICATIONS and one on each bucket each partition.
//
// # A source's two steps
//
// Each source is processed in two steps, which the model of delivery promises names and its
// replay stops between. CopyStep decides the next source and stores every copy and marker it owes:
// the checkpoint and every acknowledgement stay where they were. CommitStep commits the state batch
// with the checkpoint through the last source every copy of which is stored, and then acknowledges
// each delivery that checkpoint covers. Run takes both steps in turn, CommitStep once each
// checkpoint interval, so a checkpoint carries every source settled in its second.
//
// # Soft limits
//
// A copy or marker its admission refuses, or that the stream refuses for a passing cause, leaves
// its source unsettled under its copy id, stored again under the same id later: the partition
// copies nothing past it, and the checkpoint stays at the last source before the first unsettled
// one. While the partition is held so, its owner goes on deciding sources and looks past the
// waiting ones for a role-service sender notice, whose copies settle from ENVOY_MAILBOXES'
// reserve: it stores a notice only while no earlier unsettled source owes an unstored copy or
// marker to the notice's session, in any of its contexts, so that session's mailboxes keep source
// order; otherwise the notice waits behind that source. A control write partition 0 could not
// store, a write of an authority pass, holds the partition the same way, past the last source it
// had decided when the write was refused, until a pass stores. Writes go on in source order once
// capacity returns.
//
// # Context records
//
// A context's head reaches the core only through the store's head-record adapter
// (store.HeadRecords), which each owner reads envoy_context_records through, at the bucket stream's
// leader on the owner's own connection: a message on a head subject is a record only when the
// bucket's source stored it, and a head the context takes copies by waits until its authority parts
// and its topics' texts are read, holding its source as every held read does. An owner recovers
// each context's state from envoy_fanout, its topics by digest, and reads its scope and texts again
// from the bucket. The epoch of the bucket's source the adapter knows comes from the arm's
// configuration (Config.ContextEpoch), 0 being the first epoch, and a head of an epoch past it
// holds its source. A registration the core would apply with no position is confirmed first; a
// confirmation the head key does not settle yet holds its source too.
package scan

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/softlimit"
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

// MaxAckPending is the most deliveries partition's durable leaves unacknowledged at once: the
// sources an owner holds between two checkpoints, and those it holds unsettled at a soft limit,
// whose look-ahead for sender notices reaches no further.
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
	// Mailboxes and Notifications are the bounds of each partition owner's writer of
	// ENVOY_MAILBOXES and of ENVOY_NOTIFICATIONS: each stream's soft limit S, the reading age τ
	// and the writer bytes B_w, each required.
	Mailboxes, Notifications softlimit.Settings
	// ContextCap is the deployment's context cap, which each copy's Envoy-Session-Contexts keeps
	// (store.WriterConfig.ContextCap).
	ContextCap int
	// TTL is each copy's and marker's Nats-TTL, 0 for store.CopyTTL (store.WriterConfig.TTL).
	TTL time.Duration
	// Records reads the chains of recovery records, nil for each stream's configuration
	// (store.WriterConfig.Records).
	Records store.RecoveryRecords
	// ContextEpoch is the epoch of envoy_context_records' source into ENVOY_NOTIFICATIONS, whose
	// consumer each sourced head names (store.ContextHeadsConsumer): 1 for a bucket never restored,
	// and 0 is taken as 1.
	ContextEpoch uint64
	// ScopePermits is the contracts' scope predicate (native.ScopePermits) and Visibility the
	// reader of each project's visibility the core asks it with; both required.
	ScopePermits protocol.ScopePermits
	Visibility   protocol.VisibilityReader
	// AgentInputAfter is the agent-input cut, above which the daemon's agent-input family is
	// routed; nil routes none.
	AgentInputAfter *protocol.Position
	// FreshnessWindow is the core's freshness window (protocol.Config.FreshnessWindow), zero for the
	// spec's 60 s.
	FreshnessWindow time.Duration
	// Authority is partition 0's authority writer's configuration: its projects, Cipher and
	// account, required, and its intervals. The arm fills its Stored from the state partition 0's
	// owner recovers, and runs a pass at once on taking the partition and each PassEvery after.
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
	// Batch is how many deliveries one pull asks for, 0 for DefaultBatch.
	Batch int
	// Clock is the clock the owners' intervals run on; nil is clock.Real.
	Clock clock.Clock
	// Logger takes what the arm reports and does not stop for; nil is slog.Default.
	Logger *slog.Logger
}

// DefaultRetryEvery is Config.RetryEvery's default.
const DefaultRetryEvery = 250 * time.Millisecond

// DefaultBatch is Config.Batch's default.
const DefaultBatch = 256

// check refuses a configuration the arm cannot run with, naming what is missing.
func (cfg Config) check() error {
	switch {
	case cfg.Partitions == 0:
		return errors.New("scan: the arm's configuration names no partition count")
	case cfg.Holder == "":
		return errors.New("scan: the arm's configuration names no holder")
	case cfg.ScopePermits == nil || cfg.Visibility == nil:
		return errors.New("scan: the arm's configuration has no scope predicate or no project visibility reader")
	case cfg.RetryEvery < 0 || cfg.ContendEvery < 0 || cfg.Batch < 0:
		return errors.New("scan: an interval or the batch of the arm's configuration is negative")
	}
	for _, s := range []struct {
		name     string
		settings softlimit.Settings
	}{{"Mailboxes", cfg.Mailboxes}, {"Notifications", cfg.Notifications}} {
		if err := s.settings.Check(); err != nil {
			return fmt.Errorf("scan: the arm's %s admission: %w", s.name, err)
		}
	}
	return nil
}

func (cfg Config) logger() *slog.Logger { return cmp.Or(cfg.Logger, slog.Default()) }

func (cfg Config) clock() clock.Clock { return cmp.Or[clock.Clock](cfg.Clock, clock.Real()) }

// Counts are what a replica's owners counted since it started.
type Counts struct {
	// Stored is each source partition 0's owners took, each once: the stored series.
	Stored uint64
	// Receipts, RefusedReceipts and DeliveredAgain are the positions readers' counts
	// (store.PositionReader).
	Receipts, RefusedReceipts, DeliveredAgain uint64
	// ForeignDuplicates and MsgIDRefused are the copy writers' counts (store.CopyWriter).
	ForeignDuplicates, MsgIDRefused uint64
}

func (c *Counts) add(o Counts) {
	c.Stored += o.Stored
	c.Receipts += o.Receipts
	c.RefusedReceipts += o.RefusedReceipts
	c.DeliveredAgain += o.DeliveredAgain
	c.ForeignDuplicates += o.ForeignDuplicates
	c.MsgIDRefused += o.MsgIDRefused
}

// Arm is one replica's scan arm: it contends for each partition no live owner holds and runs each
// partition it acquires until the partition's owner stops or the arm is stopped. A partition whose
// owner stopped at a record its stream cannot load (store.ErrDamaged) it holds (store.DamageHold),
// and contends for again only once a read of the record each store.DamageRelease finds the damage
// ended: the owner's alert is only a candidate for INFRA-7052's stream-damage entry, which confirms
// it under a writer hold before any restore, and fan-out starts no restore of its own.
type Arm struct {
	conn *nats.Conn
	cfg  Config
	log  *slog.Logger

	mu sync.Mutex
	// owned is each partition the arm runs now; ended counts what the partitions it ran before
	// counted; damaged holds each partition whose owner stopped at a record it cannot load.
	owned   map[uint32]*Partition
	ended   Counts
	damaged map[uint32]*store.DamageHold
	runs    sync.WaitGroup
	// running is whether Run is running.
	running atomic.Bool
}

// New is the scan arm of cfg on conn, a connection as fan-out's storage user, which every owner of
// the replica shares.
func New(conn *nats.Conn, cfg Config) (*Arm, error) {
	if err := cfg.check(); err != nil {
		return nil, err
	}
	return &Arm{conn: conn, cfg: cfg, log: cfg.logger(), owned: map[uint32]*Partition{}, damaged: map[uint32]*store.DamageHold{}}, nil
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

// Run contends for partitions, at once and each ContendEvery after, and runs each it acquires in a
// goroutine of its own, until ctx ends; then it waits for each partition's loop to end, leaving
// each partition it owns for Drain, and returns. A round reads the liveness bucket once, unless
// the arm runs every partition: a partition whose liveness key holds no value has no live owner,
// and the arm acquires it while it runs fewer partitions than its share, the partition count over
// the replicas the bucket names live with this one, rounded up. Before each acquisition it waits a
// random part of a round and reads the bucket again, so replicas that start together share the
// partitions out.
func (a *Arm) Run(ctx context.Context) error {
	if !a.running.CompareAndSwap(false, true) {
		return errors.New("scan: the arm runs already")
	}
	defer a.running.Store(false)
	js, err := jetstream.New(a.conn)
	if err != nil {
		return fmt.Errorf("scan: open JetStream: %w", err)
	}
	liveness, err := js.KeyValue(ctx, topology.FanoutLivenessBucket)
	if err != nil {
		return fmt.Errorf("scan: open %s: %w", topology.FanoutLivenessBucket, err)
	}
	every := cmp.Or(a.cfg.ContendEvery, store.LivenessReadEvery)
	clk := a.cfg.clock()
	for {
		a.contend(ctx, liveness, every)
		select {
		case <-ctx.Done():
			a.runs.Wait()
			return nil
		case <-clk.After(every):
		}
	}
}

// contend is one round of Run's contention, after the reads of damaged records that are due
// (release).
func (a *Arm) contend(ctx context.Context, liveness jetstream.KeyValue, every time.Duration) {
	a.release(ctx)
	if len(a.Owned()) == int(a.cfg.Partitions) {
		return
	}
	live, ok := a.readLiveness(ctx, liveness)
	for _, partition := range a.order() {
		if ctx.Err() != nil || !ok {
			return
		}
		if !a.free(live, partition) {
			continue
		}
		// A replica that started beside this one may be acquiring too: wait a random part of the
		// round, then read again.
		if a.cfg.clock().Sleep(ctx, rand.N(every/4+1)) != nil {
			return
		}
		if live, ok = a.readLiveness(ctx, liveness); !ok || !a.free(live, partition) {
			continue
		}
		p, err := Activate(ctx, a.conn, a.cfg, partition)
		if err != nil {
			if ctx.Err() == nil {
				a.log.Info("the scan arm did not acquire a partition; it contends again next round",
					"partition", partition, "holder", a.cfg.Holder, "error", err)
			}
			continue
		}
		live[partition] = a.cfg.Holder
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
			hold, damaged := store.HoldDamage(err, a.cfg.clock().Now())
			if damaged {
				a.log.Warn("a partition's owner stopped at a record its stream cannot load; the replica contends for the partition again only once the damage ends",
					"partition", partition, "holder", a.cfg.Holder, "error", err)
			} else {
				a.log.Warn("a partition's owner stopped; the replica contends for the partition again",
					"partition", partition, "holder", a.cfg.Holder, "error", err)
			}
			p.Close()
			a.mu.Lock()
			delete(a.owned, partition)
			a.ended.add(p.Counts())
			if damaged {
				a.damaged[partition] = hold
			}
			a.mu.Unlock()
		}()
	}
}

// release reads again each damaged record whose read is due (store.DamageHold.Release), and lets
// the arm contend again for each partition whose damage has ended.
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
			a.log.Warn("the read of a damaged partition's record failed; the replica reads it again later", "partition", partition, "holder", a.cfg.Holder, "error", err)
		case released:
			a.log.Info("a damaged partition's record reads whole, is deleted or has left the stream; the replica contends for the partition again", "partition", partition, "holder", a.cfg.Holder)
			a.mu.Lock()
			delete(a.damaged, partition)
			a.mu.Unlock()
		}
	}
}

// readLiveness is the holder of each partition whose liveness key holds a value, read from the
// liveness bucket one key at a time, and false where a key cannot be read, so the arm acquires
// nothing it cannot see is free.
func (a *Arm) readLiveness(ctx context.Context, liveness jetstream.KeyValue) (map[uint32]string, bool) {
	live := map[uint32]string{}
	for p := range a.cfg.Partitions {
		entry, err := liveness.Get(ctx, store.LivenessKey(p))
		switch {
		case errors.Is(err, jetstream.ErrKeyNotFound):
		case err != nil:
			return nil, false
		default:
			value, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](entry.Value())
			if err != nil {
				return nil, false
			}
			live[p] = value.Holder
		}
	}
	return live, true
}

// free reports whether partition has no live owner in live, nor is one the arm runs or holds for
// damage, while the arm runs fewer partitions than its share: the partition count over the live
// holders live names, this replica among them, rounded up.
func (a *Arm) free(live map[uint32]string, partition uint32) bool {
	holders := map[string]bool{a.cfg.Holder: true}
	for _, holder := range live {
		holders[holder] = true
	}
	share := (int(a.cfg.Partitions) + len(holders) - 1) / len(holders)
	a.mu.Lock()
	defer a.mu.Unlock()
	_, mine := a.owned[partition]
	_, owned := live[partition]
	_, held := a.damaged[partition]
	return !mine && !owned && !held && len(a.owned) < share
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
