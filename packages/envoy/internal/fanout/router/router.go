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
// state batch, the router checkpoint alone, commits only while the owner key is still at the
// router's revision, and it acknowledges a delivery of its durable only once a checkpoint it
// committed passes the source, a source no partition concerns included; so a router crash repeats
// work but discards no source an owner has not confirmed.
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
// that follows it, from the router's own index of follows); a context record, its session's
// partition; an authority change or pass record, every partition; and nothing else. The index
// takes each context record through the arm's adapter in source order, and starts from the
// context states the owners committed, so it may name a partition a source does not reach, which
// the owner's core then copies nothing to, and never leaves out one it reaches.
//
// # A source's two steps
//
// CopyStep takes the next source and routes it to every partition it concerns: each owner takes
// it after every source routed to it before, decides it and stores every copy and marker its
// admission allows, and then confirms (StepCopy); neither any checkpoint nor any acknowledgement
// moves. CommitStep asks each owner for a checkpoint through the last source copied (StepCommit):
// each answers only once its copies and a checkpoint that passes the source are durable. The
// router then commits its own checkpoint through the last source every owner it concerns has
// confirmed so, and acknowledges each delivery that checkpoint covers. Run takes CopyStep for each
// source and CommitStep once each checkpoint interval. The router routes one source at a time, to
// its owners at once: no later source is routed until each owner it concerns has confirmed its copy
// step. So a partition with no owner holds every later source until a replica takes it over, and an
// owner whose core holds a source for a read confirms no later source until the read resumes it;
// a source whose copies wait unsettled at a soft limit holds nothing, since its owner confirms its
// copy step and keeps its checkpoint before it.
//
// # Owners
//
// An owner (Owner) is a scan arm partition owner run with no durable and no tail reader, which
// takes its sources from routes, and refuses a route whose term is below the router term it last
// read, from the router's owner key. A route names the last source the router routed to the
// partition before it (Route.After); an owner that has not taken that source, a new owner of the
// partition among them, answers that it is behind, and the router routes it again every source
// since its last checkpoint that concerns the partition, in order, before the one it routes now.
//
// # Presence and positions
//
// The router reads envoy_presence and envoy_session_positions once, through one tail reader of each
// (store.Owner.ReadTail), and publishes each write to the owner of its session's partition
// (store.TailSession), whose fed readers take it (StepPresence, StepPosition); an owner that takes
// its partition over asks the router for the newest value of each of its keys (TailSubject).
// Nothing is acknowledged for them: they are the newest values of two buckets, which a new router
// reads again.
//
// # Context records
//
// A context record reaches the router's index and each owner's core only through the arm's
// adapter (scan.ContextRecords), which its caller gives it: the stored record's shape waits on its
// redesign, so no reader of ENVOY_NOTIFICATIONS' context subjects is built here.
package router

import (
	"cmp"
	"errors"
	"fmt"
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
// sources the router holds between two of its checkpoints, and those an owner holds unsettled at a
// soft limit.
const MaxAckPending = 10000

// ConsumerConfig is the router's durable on ENVOY_NOTIFICATIONS as provisioning declares it: named
// Durable(), from the stream's first source, with explicit acknowledgements, and with no filter, so
// it delivers every subject the stream captures.
func ConsumerConfig() jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:       Durable(),
		Description:   "fan-out's read-once router",
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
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

// TailSubject is the subject on which a partition's new owner asks the router for the newest value
// of each of its keys of envoy_presence and envoy_session_positions (TailRequest).
const TailSubject = RoutePrefix + "tail"

// InboxPrefix is the inbox prefix of fan-out's storage connections, the router's among them: each
// answer to one of its requests, JetStream's and an owner's confirmation of a route, comes on
// _INBOX_envoy_fanout.<id>, the one reply family fan-out's grant lets it take.
const InboxPrefix = "_INBOX_envoy_fanout"

// DefaultRouteWait is Config.RouteWait's default.
const DefaultRouteWait = 2 * time.Second

// Config is what a replica's router arm, its router and each owner it runs, runs with.
type Config struct {
	// Config is each owner's configuration, as the scan arm's owners run with it; the router takes
	// from it the partition count, the holder, ENVOY_NOTIFICATIONS' admission, which its copy fence
	// is admitted through, the adapter of context records, and the intervals.
	scan.Config
	// RouteWait is how long the router waits for an owner's answer to a route before it sends the
	// route again, and an owner for the router's answer to a tail request; 0 for DefaultRouteWait.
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
	case cfg.Contexts == nil:
		return errors.New("router: the arm's configuration has no adapter of context records")
	case cfg.RouteWait < 0 || cfg.RetryEvery < 0 || cfg.ContendEvery < 0 || cfg.Batch < 0:
		return errors.New("router: an interval or the batch of the arm's configuration is negative")
	}
	if err := cfg.Notifications.Check(); err != nil {
		return fmt.Errorf("router: the arm's Notifications admission: %w", err)
	}
	return nil
}

func (cfg Config) logger() *slog.Logger { return cmp.Or(cfg.Logger, slog.Default()) }

func (cfg Config) clock() clock.Clock { return cmp.Or[clock.Clock](cfg.Clock, clock.Real()) }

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
	// Receipts, RefusedReceipts and DeliveredAgain are the owners' positions readers' counts, and
	// ForeignDuplicates and MsgIDRefused their copy writers' (scan.Counts).
	Receipts, RefusedReceipts, DeliveredAgain uint64
	ForeignDuplicates, MsgIDRefused           uint64
}

// addOwner adds an owner's counts, but its stored series, which the router counts.
func (c *Counts) addOwner(o scan.Counts) {
	c.Receipts += o.Receipts
	c.RefusedReceipts += o.RefusedReceipts
	c.DeliveredAgain += o.DeliveredAgain
	c.ForeignDuplicates += o.ForeignDuplicates
	c.MsgIDRefused += o.MsgIDRefused
}

func (c *Counts) add(o Counts) {
	c.Stored += o.Stored
	c.Routes += o.Routes
	c.RouterTerms += o.RouterTerms
	c.Receipts += o.Receipts
	c.RefusedReceipts += o.RefusedReceipts
	c.DeliveredAgain += o.DeliveredAgain
	c.ForeignDuplicates += o.ForeignDuplicates
	c.MsgIDRefused += o.MsgIDRefused
}
