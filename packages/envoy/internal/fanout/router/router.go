// Package router is fan-out's read-once arm: one router reads every source of
// ENVOY_NOTIFICATIONS once, through one durable (Durable), and routes each to the owners of the
// partitions it concerns, which decide and copy it with the same protocol core and store as the
// scan arm's owners (scan.ActivateRouted). A replica (Arm) contends for the router and for each
// partition no live owner holds, and runs each it acquires.
//
// # The router
//
// The router holds a slot of its own as an owner holds its partition (store.RouterSlot): the owner
// key owner.router and the checkpoint checkpoint.router in envoy_fanout, its own term, its liveness
// key and its own copy fence, notifications.envoy.fanout.owner.router, taken by the same
// acquisition (store.Acquire), which a takeover of the router runs again at a higher term. Its
// state batches save its private routing view beside its checkpoint under the
// router owner revision. It acknowledges a delivery only once that checkpoint
// passes its source, so a crash repeats work but discards no unconfirmed source.
//
// # Routes
//
// A route is a core NATS request on RouteSubject(partition) in the store account, which stores
// nothing and creates no stream, carrying the source's stream identity and sequence and the
// router's term (Route); the owner answers on the router connection's inbox, under InboxPrefix
// (Confirmation). A route with no answer within the router's bound is sent again with the same
// source, which the owner's copy ids make idempotent. A source concerns: for a data source, the
// partitions of the contexts it may reach (its session's for direct mail, an agent input or a
// sender notice; for a topic or a repository's event, each partition with a registered context
// that follows it, from the router's own index of contexts); a context's head, its session's
// partition; an authority change or pass record, every partition; and nothing else. The index
// takes each head through the head-record adapter in source order and starts
// from its own checkpointed routing view, never partition context keys.
//
// # A source's two steps
//
// CopyStep takes the next source and routes it to every partition it concerns, to each at once:
// each owner takes it after every source routed to it before, decides it and stores every copy and
// marker the stream accepts, and then confirms (StepCopy); neither any checkpoint nor any
// acknowledgement moves. CommitStep asks each owner for a checkpoint through the last source below
// the first one some owner it concerns has not confirmed (StepCommit): each answers only once its
// copies and a checkpoint that passes the source are durable. The router then commits its own
// checkpoint through the last source every owner it concerns has confirmed so, and acknowledges
// each delivery that checkpoint covers.
//
// Run routes each source as it takes it, waiting for no earlier source's confirmations, and takes
// CommitStep once each checkpoint interval. Each partition's copy steps go out on a lane of its
// own, in source order, each once its owner has confirmed the one before, beside every other
// partition's: no copy step waits for another partition's confirmation, so the partitions of a
// lost replica resume together. A lane holds at most scan.Config.Batch copy steps its owner has not
// confirmed, and a full lane holds every later source until its owner confirms one. So a partition
// with no owner holds the router's checkpoint, and every later source once its lane is full, until
// a replica takes it over, and an owner whose core holds a source for a read confirms no later
// source until the read resumes it. A source whose copies wait unsettled, because a full stream
// refuses them, holds nothing while fewer than Batch decided sources sit above its owner's
// committed checkpoint: the owner confirms its copy step and keeps its checkpoint before it. An
// owner that holds Batch such sources commits a checkpoint at once where the first of them is
// settled, rather than wait up to a checkpoint interval for the router's commit step, and otherwise
// takes no further route until it can, so its lane routes nothing past it meanwhile.
//
// # Owners
//
// An owner (Owner) is a scan arm partition owner run with no durable on ENVOY_NOTIFICATIONS, which
// takes its sources from routes, and refuses a route whose term is below the router term it last
// read, from the router's owner key. A route names the last source the router routed to the
// partition before it (Route.After); an owner that has not taken that source, a new owner of the
// partition among them, answers that it is behind, and the router routes it again every source
// since its last checkpoint that concerns the partition, in order, before the one it routes now.
//
// # Presence and positions
//
// Each owner reads envoy_presence and envoy_session_positions itself, as the scan arm's owner does:
// through its partition's provisioned reader durable on each bucket (scan.ReaderDurable), reset to
// the position its checkpoint names at its activation and takeover. The router reads neither.
//
// # Context records
//
// A context's head reaches the router's index and each owner's core only through the store's
// head-record adapter (store.HeadRecords), which reads envoy_context_records on each one's own
// connection.
package router

import (
	"cmp"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
)

// Durable is the name of the router's one durable on ENVOY_NOTIFICATIONS, envoy-fanout-router.
// Provisioning makes it (ConsumerConfig); fan-out never creates a durable.
func Durable() string { return "envoy-fanout-router" }

// AckWait is how long the router's durable leaves a delivery unacknowledged before it delivers the
// source again. The router acknowledges a source once its checkpoint passes it, within a checkpoint
// interval of every concerned owner's confirmation; after a takeover the new router reads the
// sources a former router's deliveries hold directly from the stream (store.Owner.ReadSkipped).
const AckWait = 30 * time.Second

// MaxAckPending is the most deliveries the router's durable leaves unacknowledged at once: the
// sources the router holds between two of its checkpoints, and those above their owners'
// committed checkpoints, at most scan.Config.Batch for each partition.
const MaxAckPending = 10000

// ConsumerConfig is the router's durable on ENVOY_NOTIFICATIONS as provisioning declares it: named
// Durable(), from the stream's first source, with cumulative acknowledgements, which the router
// gives in the order it holds its deliveries and never past its checkpoint (store.Owner.Hold), and
// with no filter, so it delivers every subject the stream captures.
func ConsumerConfig() jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:       Durable(),
		Description:   "fan-out's read-once router",
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckAllPolicy,
		AckWait:       AckWait,
		MaxAckPending: MaxAckPending,
	}
}

// RoutePrefix starts every subject of the router's routes, in the store account.
const RoutePrefix = "envoy.fanout.v1.route."

// RouteFamily is every subject of the router's routes, which fan-out's storage user publishes and
// subscribes to.
const RouteFamily = RoutePrefix + ">"

// RouteSubject is the subject of the routes to partition's owner,
// envoy.fanout.v1.route.partition.<partition>.
func RouteSubject(partition uint32) string {
	return RoutePrefix + "partition." + strconv.FormatUint(uint64(partition), 10)
}

// InboxPrefix is the inbox prefix of fan-out's storage connections, the router's among them: each
// answer to one of its requests, JetStream's and an owner's confirmation of a route, comes on
// _INBOX_envoy_fanout.<id>, the one reply family fan-out's grant lets it take.
const InboxPrefix = "_INBOX_envoy_fanout"

// DefaultRouteWait is Config.RouteWait's default.
const DefaultRouteWait = 2 * time.Second

// Config is what a replica's router arm, its router and each owner it runs, runs with.
type Config struct {
	// Config is each owner's configuration, as the scan arm's owners run with it; the router takes
	// from it the partition count, the holder, the epoch of envoy_context_records' source, and the
	// intervals.
	scan.Config
	// RouteWait is how long the router waits for an owner's answer to a route before it sends the
	// route again; 0 for DefaultRouteWait.
	RouteWait time.Duration
}

// check refuses a configuration the router cannot run with, naming what is missing; ActivateOwner
// has the scan arm check an owner's.
func (cfg Config) check() error {
	switch {
	case cfg.Partitions == 0:
		return errors.New("router: the arm's configuration names no partition count")
	case cfg.Holder == "":
		return errors.New("router: the arm's configuration names no holder")
	case cfg.RouteWait < 0 || cfg.RetryEvery < 0 || cfg.ContendEvery < 0 || cfg.Batch < 0:
		return errors.New("router: an interval or the batch of the arm's configuration is negative")
	}
	return nil
}

func (cfg Config) logger() *slog.Logger { return cmp.Or(cfg.Logger, slog.Default()) }

func (cfg Config) clock() clock.Clock { return cmp.Or[clock.Clock](cfg.Clock, clock.Real()) }

// withShared is cfg with a ClockSkew and ValidationClaims of its own where it names none
// (scan.Config.ClockSkew, scan.Config.ValidationClaims), which the router and every owner of the
// replica share.
func (cfg Config) withShared() Config {
	if cfg.ClockSkew == nil {
		cfg.ClockSkew = store.NewClockSkew(cfg.logger().With("holder", cfg.Holder))
	}
	if cfg.ValidationClaims == nil {
		cfg.ValidationClaims = &store.ValidationClaims{}
	}
	return cfg
}

func (cfg Config) routeWait() time.Duration { return cmp.Or(cfg.RouteWait, DefaultRouteWait) }

func (cfg Config) retryEvery() time.Duration { return cmp.Or(cfg.RetryEvery, scan.DefaultRetryEvery) }

func (cfg Config) checkpointEvery() time.Duration {
	return cmp.Or(cfg.CheckpointEvery, store.CheckpointEvery)
}

func (cfg Config) batch() int { return cmp.Or(cfg.Batch, scan.DefaultBatch) }

// Counts are what a replica's router and owners counted since it started.
type Counts struct {
	// Stored is each source the replica's routers took, each once: the stored series.
	Stored uint64
	// Routes is each route request a router sent, every one sent again included: the read-once
	// arm's extra hop.
	Routes uint64
	// RouterTerms is each term of the router this replica took.
	RouterTerms uint64
	// Receipt counts come from the owners' positions readers; duplicate and refused-id counts
	// come from their copy writers (scan.Counts).
	Receipts, RefusedReceipts, DeliveredAgain              uint64
	ForeignDuplicates, UnconfirmedDuplicates, MsgIDRefused uint64
	// RefusedSenderNotices is the addressed owners' live decoder-refusal count (scan.Counts).
	RefusedSenderNotices uint64
	// Maxima are the owners' largest readings, by partition (scan.Counts).
	scan.Maxima
}

// addOwner adds an owner's counts, but its stored series, which the router counts.
func (c *Counts) addOwner(o scan.Counts) {
	c.Receipts += o.Receipts
	c.RefusedReceipts += o.RefusedReceipts
	c.DeliveredAgain += o.DeliveredAgain
	c.ForeignDuplicates += o.ForeignDuplicates
	c.UnconfirmedDuplicates += o.UnconfirmedDuplicates
	c.MsgIDRefused += o.MsgIDRefused
	c.RefusedSenderNotices += o.RefusedSenderNotices
	c.Maxima.Add(o.Maxima)
}

func (c *Counts) add(o Counts) {
	c.Stored += o.Stored
	c.Routes += o.Routes
	c.RouterTerms += o.RouterTerms
	c.Receipts += o.Receipts
	c.RefusedReceipts += o.RefusedReceipts
	c.DeliveredAgain += o.DeliveredAgain
	c.ForeignDuplicates += o.ForeignDuplicates
	c.UnconfirmedDuplicates += o.UnconfirmedDuplicates
	c.MsgIDRefused += o.MsgIDRefused
	c.RefusedSenderNotices += o.RefusedSenderNotices
	c.Maxima.Add(o.Maxima)
}
