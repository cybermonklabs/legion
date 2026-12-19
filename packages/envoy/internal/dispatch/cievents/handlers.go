package cievents

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Message is one CI-lane message as the intake read it: a GitHub delivery, or a repair or backfill
// answer (Repair != nil). Kind is the kind its handlers are registered under: the subject's last
// token for a delivery, the payload's kind for a repair. ID is its claim in applied_deliveries: a
// delivery's X-GitHub-Delivery, a repair's message id. StreamEpoch and StreamSeq are the pair every
// row the message writes keeps, epoch first (D6); PublishedAt is its publish time.
//
// A replay (contracts.RepairReplay) reaches a handler as the delivery it stands for: Repair nil, the
// original body in Envelope.Payload, ID the original delivery, and StreamEpoch, StreamSeq and
// PublishedAt the parked message's own, with Replayed true.
//
// A message the intake read from a parked row has no JetStream message behind it: CanHold answers
// false, and AfterCommit is nil.
type Message struct {
	Subject     string
	Kind        string
	StreamEpoch int64
	StreamSeq   uint64
	PublishedAt time.Time
	ID          string
	Envelope    contracts.Envelope
	Repair      *contracts.CIRepair
	Replayed    bool
	CanHold     func() bool               // false once MaxHeld messages are held
	AfterCommit func(func(h HeldMessage)) // the work of a handler that returns Held, run after the batch commits
}

// Applied is what one handler's apply changed: the head (lower(repo) as the payload names it, and the
// commit) whose record it wrote, and whether any stored fact changed.
type Applied struct {
	Repo, SHA string
	Changed   bool
}

// Handler applies one kind; several may register on a kind, each under its own effect name, the
// claim of a message's apply in applied_deliveries (delivery_id, effect).
type Handler struct {
	Kind, Effect string
	Version      int
	Apply        func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error)
	Rederive     func(ctx context.Context, pool *store.Pool) error // nil where the version derives nothing from rows
}

// ErrPoison is a handler's answer for a message no retry can apply: the intake parks it as poison
// with the error text.
var ErrPoison = errors.New("cievents: a CI-lane message no retry can apply")

// ErrNoHandler names a message whose kind this build has no handler for: the intake parks it as
// no_handler, payload kept, and the kind's first handler replays it.
var ErrNoHandler = errors.New("cievents: no handler for the message's kind in this build")

// Held leaves the message's acknowledgement to the work the handler registered with AfterCommit (D6).
var Held = errors.New("cievents: the handler holds the message")

// RetryLater, returned before any write when CanHold is false, hands the message back with a
// 1-minute delay; for a replayed row it leaves the row parked until its backoff passes. A handler
// may wrap it to say why.
var RetryLater = errors.New("cievents: hold the message later")

// NeedsMessage is a handler's answer for a replayed row whose work needs a hold: the intake publishes
// the row again as a replay message (contracts.RepairReplay), which reaches the handler as a live
// message it can hold.
var NeedsMessage = errors.New("cievents: the handler needs a live message to hold")

// HeldMessage is the handle of a held message, which its holder acknowledges once its work is done.
type HeldMessage struct {
	Ack          func() error
	NakWithDelay func(time.Duration) error
	InProgress   func() error
	StreamSeq    uint64
	StreamTime   time.Time
}

// MaxHeld is how many messages may be held at once (D6); past it CanHold answers false.
const MaxHeld = 500

// Registry holds the handlers of each kind. The intake applies a message with every handler of its
// kind, in the order they registered.
type Registry struct {
	mu       sync.RWMutex
	handlers map[string][]Handler
}

// NewRegistry is a registry holding handlers.
func NewRegistry(handlers ...Handler) *Registry {
	r := &Registry{handlers: map[string][]Handler{}}
	for _, h := range handlers {
		r.Register(h)
	}
	return r
}

// Register adds h to its kind's handlers.
func (r *Registry) Register(h Handler) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handlers[h.Kind] = append(r.handlers[h.Kind], h)
}

// Handlers are kind's handlers, none where this build has no handler for it.
func (r *Registry) Handlers(kind string) []Handler {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.handlers[kind])
}

// Kinds are the kinds the registry holds a handler for, sorted.
func (r *Registry) Kinds() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	kinds := make([]string, 0, len(r.handlers))
	for kind := range r.handlers {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	return kinds
}

var defaultRegistry = NewRegistry()

// Register adds h to the build's registry (Default), which the server's intake applies by.
func Register(h Handler) { defaultRegistry.Register(h) }

// Default is the build's registry: every handler a package of this build registered.
func Default() *Registry { return defaultRegistry }
