package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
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
	// Lock, where set, takes the row locks of a batch's messages of the handler's kind once, before
	// the batch's first savepoint, so two batches take the locks of the rows they share in one order
	// and do not deadlock on them (plan W2-E1 Step 3). nil where Apply's own locks are enough.
	Lock func(ctx context.Context, tx pgx.Tx, msgs []Message) error
}

// lockBatch runs each Lock of a handler of a kind batch holds, once, with the batch's messages of
// that kind that decoded, the kinds in name order. A message that did not decode is parked by its
// apply and locks nothing.
func lockBatch(ctx context.Context, tx pgx.Tx, registry *Registry, batch []decoded) error {
	byKind := map[string][]Message{}
	for _, d := range batch {
		if d.err == nil {
			byKind[d.msg.Kind] = append(byKind[d.msg.Kind], d.msg)
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(byKind)) {
		for _, handler := range registry.Handlers(kind) {
			if handler.Lock == nil {
				continue
			}
			if err := handler.Lock(ctx, tx, byKind[kind]); err != nil {
				return fmt.Errorf("cievents: lock the batch's %s rows (%s): %w", kind, handler.Effect, err)
			}
		}
	}
	return nil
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

// ReplayBatchSize is how many parked rows one replay transaction takes (D6): one parked batch runs
// between two fetched batches until none remains.
const ReplayBatchSize = 100

// MaxReplayAttempts is how many RetryLater answers a parked row waits through before it is parked
// poison with the last one's error (D6, ledger row 22).
const MaxReplayAttempts = 24

// replayBackoff is the wait before a parked row whose handler answered RetryLater after attempts
// earlier ones is due again: 2^attempts minutes, at most an hour.
func replayBackoff(attempts int) time.Duration {
	if attempts >= 6 {
		return time.Hour
	}
	return min(time.Minute<<attempts, time.Hour)
}

// Replayer replays the parked no_handler rows of the kinds its registry handles (D6, "Projection
// versions, and replay at every bind"), whatever version parked them: in (stream_epoch,
// stream_seq) order, a batch of ReplayBatchSize rows a transaction, each row under its own
// savepoint with its claims. A replayed row has no JetStream message behind it, so it cannot be
// held: a handler finishes it inline and the row is deleted, or answers RetryLater, which leaves
// it parked with attempts + 1 and not_before its backoff on, or NeedsMessage, which publishes the
// row again as a replay message (contracts.RepairReplay) and deletes it once the stream
// acknowledged that. Its gauge of attempts per kind (Attempts) is set by each due check (Due), from
// the same index-only read, never by a periodic query.
type Replayer struct {
	registry *Registry
	publish  func(ctx context.Context, item contracts.Envelope) error

	mu       sync.Mutex
	attempts map[string]int
}

// parkedKey is a parked row's key, its pair.
type parkedKey struct {
	epoch int64
	seq   uint64
}

// NewReplayer is a replayer of registry's kinds that publishes a replay message through publish,
// which returns once the stream acknowledged it (a duplicate the stream holds already included).
func NewReplayer(registry *Registry, publish func(ctx context.Context, item contracts.Envelope) error) *Replayer {
	return &Replayer{registry: registry, publish: publish, attempts: map[string]int{}}
}

// Due reports whether a no_handler row of a kind the registry handles is parked and due at now, and
// sets the gauge of attempts (Attempts) to the most attempts of a retried row of each such kind. It
// is one statement of two index-only probes per kind, each reading one index entry whatever the
// backlog: the kind's earliest not_before from ci_event_parked_due (kind, not_before, ...), and its
// most attempts from ci_event_parked_retried (kind, attempts) where attempts > 0.
func (r *Replayer) Due(ctx context.Context, q store.Queryer, now time.Time) (bool, error) {
	kinds := r.registry.Kinds()
	most := map[string]int{}
	due := false
	if len(kinds) > 0 {
		rows, err := q.Query(ctx, `select k.kind,
				coalesce((select min(p.not_before) from ci_event_parked p
					where p.reason = 'no_handler' and p.kind = k.kind) <= $2, false),
				coalesce((select max(p.attempts) from ci_event_parked p
					where p.reason = 'no_handler' and p.kind = k.kind and p.attempts > 0), 0)
			from unnest($1::text[]) as k(kind)`, kinds, now)
		if err != nil {
			return false, err
		}
		for rows.Next() {
			var kind string
			var kindDue bool
			var attempts int
			if err := rows.Scan(&kind, &kindDue, &attempts); err != nil {
				rows.Close()
				return false, err
			}
			due = due || kindDue
			if attempts > 0 {
				most[kind] = attempts
			}
		}
		if err := rows.Err(); err != nil {
			return false, err
		}
	}
	r.mu.Lock()
	r.attempts = most
	r.mu.Unlock()
	return due, nil
}

// Attempts is the gauge envoy_dispatch_ci_parked_retry_attempts{kind} as the last due check (Due)
// read it: for each handled kind with a row that waits after a RetryLater, the most attempts of any.
func (r *Replayer) Attempts() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.attempts)
}

// ReplayOutcome is what one replay batch did: the rows it took, the rows applied and deleted by
// kind, and the rows left to wait, parked poison, and published again, and the rows it published
// again that another batch claimed before this one settled them (Moved), which it left as they were.
type ReplayOutcome struct {
	Rows        int
	Applied     map[string]int
	Retried     int
	Poisoned    int
	Republished int
	Moved       int
}

// parkedRow is one ci_event_parked row a replay batch took.
type parkedRow struct {
	key       parkedKey
	kind      string
	subject   string
	payload   string
	published time.Time
	attempts  int
}

// Batch replays up to ReplayBatchSize due rows at now in one transaction of pool, which BatchBegin
// bounds and which holds durable's key (DurableKey) from before it begins, as the intake's batches
// do. An error other than a row's own (RetryLater, NeedsMessage, ErrPoison, a data or integrity
// error) rolls the whole batch back, leaving every row as it was. A row whose handler needs a hold
// is published again as a replay message once the batch has committed (publishReplays), so no
// transaction stays open across a publish.
func (r *Replayer) Batch(ctx context.Context, pool *store.Pool, durable string, now time.Time) (ReplayOutcome, error) {
	outcome := ReplayOutcome{Applied: map[string]int{}}
	kinds := r.registry.Kinds()
	if len(kinds) == 0 {
		return outcome, nil
	}
	tx, err := pool.BeginHolding(ctx, pgx.TxOptions{BeginQuery: BatchBegin}, store.HoldKeys(DurableKey(durable)))
	if err != nil {
		return outcome, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	parked, err := dueRows(ctx, tx, kinds, now)
	if err != nil {
		return outcome, err
	}
	outcome.Rows = len(parked)
	var replays []replayPublish
	for _, row := range parked {
		if _, err := r.replayRow(ctx, tx, row, now, &outcome, &replays); err != nil {
			return outcome, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return outcome, err
	}
	return outcome, r.publishReplays(ctx, pool, durable, now, replays, &outcome)
}

// replayPublish is a row a replay batch claimed to publish again as its replay message, and the
// claim: the not_before the batch gave the row (claimRepublish).
type replayPublish struct {
	row      parkedRow
	envelope contracts.Envelope
	claim    time.Time
}

// republishClaim is how long a row a batch claimed to publish again stays out of every later
// batch (claimRepublish): its publish and the delete after it take well under it, and a row whose
// delete a crash stopped is published again once it lapses. The copy published twice carries one
// replay id (SourceEventID), so its second apply is refused as a duplicate.
const republishClaim = time.Minute

// claimRepublish moves the row at key's next try to claim, in the batch's transaction, so no later
// batch takes it while it is published.
func claimRepublish(ctx context.Context, tx pgx.Tx, key parkedKey, claim time.Time) error {
	_, err := tx.Exec(ctx, `update ci_event_parked set not_before = $3 where stream_epoch = $1 and stream_seq = $2`,
		key.epoch, int64(key.seq), claim)
	return err
}

// publishReplays publishes each claimed row's replay message, outside any transaction, and then
// settles the row (settleReplay).
func (r *Replayer) publishReplays(ctx context.Context, pool *store.Pool, durable string, now time.Time, replays []replayPublish, outcome *ReplayOutcome) error {
	for _, replay := range replays {
		if err := r.settleReplay(ctx, pool, durable, now, replay, r.publish(ctx, replay.envelope), outcome); err != nil {
			return err
		}
	}
	return nil
}

// parkedRowWait is the parked row at ($1, $2), for update. A replay batch of the previous release
// takes it with no durable key, so a settle takes it NOWAIT and waits for it outside
// (store.HoldStep.AwaitingRows).
const parkedRowWait = `select 1 from ci_event_parked where stream_epoch = $1 and stream_seq = $2 for update`

// settleReplay deletes replay's row where its publish answered nil, and otherwise leaves it to try
// again (retry), in a transaction of its own that holds durable's key and the row. It writes the row
// only while the row is still the no_handler row of this batch's claim: a claim that lapsed before
// the settle can have let another batch claim the row and settle it, or the previous release's
// replay take it, and then the settle changes nothing and counts the row as moved.
func (r *Replayer) settleReplay(ctx context.Context, pool *store.Pool, durable string, now time.Time, replay replayPublish, published error, outcome *ReplayOutcome) error {
	key := replay.row.key
	step := store.HoldKeys(DurableKey(durable)).AwaitingRows(parkedRowWait, parkedRowWait+` nowait`, key.epoch, int64(key.seq))
	return pool.RunHolding(ctx, pgx.TxOptions{}, []store.HoldStep{step}, func(tx pgx.Tx) error {
		row := replay.row
		err := tx.QueryRow(ctx, `select attempts from ci_event_parked
			where stream_epoch = $1 and stream_seq = $2 and reason = 'no_handler' and not_before = $3`,
			key.epoch, int64(key.seq), replay.claim).Scan(&row.attempts)
		if errors.Is(err, pgx.ErrNoRows) {
			outcome.Moved++
			return nil
		}
		if err != nil {
			return err
		}
		if published != nil {
			_, err := r.retry(ctx, tx, row, now, fmt.Errorf("publish the row again as a replay message: %w", published), outcome)
			return err
		}
		if err := deleteParked(ctx, tx, key); err != nil {
			return err
		}
		outcome.Republished++
		return nil
	})
}

// dueRows takes, for update, the due no_handler rows of kinds at now, oldest pair first.
func dueRows(ctx context.Context, tx pgx.Tx, kinds []string, now time.Time) ([]parkedRow, error) {
	rows, err := tx.Query(ctx, `select stream_epoch, stream_seq, kind, subject, payload, published_at, attempts
		from ci_event_parked
		where reason = 'no_handler' and kind = any($1) and not_before <= $2
		order by stream_epoch, stream_seq
		limit $3
		for update skip locked`, kinds, now, ReplayBatchSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var parked []parkedRow
	for rows.Next() {
		var row parkedRow
		var seq int64
		if err := rows.Scan(&row.key.epoch, &seq, &row.kind, &row.subject, &row.payload, &row.published, &row.attempts); err != nil {
			return nil, err
		}
		row.key.seq = uint64(seq)
		parked = append(parked, row)
	}
	return parked, rows.Err()
}

// replayRow replays row in tx under a savepoint of its own, and answers whether it is left waiting.
// A row whose handler needs a hold is claimed and appended to replays, for Batch to publish once tx
// has committed.
func (r *Replayer) replayRow(ctx context.Context, tx pgx.Tx, row parkedRow, now time.Time, outcome *ReplayOutcome, replays *[]replayPublish) (waiting bool, err error) {
	msg, err := Decode(Raw{
		Subject: row.subject, Data: []byte(row.payload), StreamEpoch: row.key.epoch, StreamSeq: row.key.seq,
		PublishedAt: row.published,
	})
	if err != nil {
		outcome.Poisoned++
		return false, setParked(ctx, tx, row.key, ParkedUndecodable, err)
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return false, err
	}
	_, _, applyErr := applyHandlers(ctx, savepoint, r.registry.Handlers(row.kind), msg, nil)
	if applyErr == nil {
		if err := savepoint.Commit(ctx); err != nil {
			return false, err
		}
		outcome.Applied[row.kind]++
		return false, deleteParked(ctx, tx, row.key)
	}
	if err := savepoint.Rollback(ctx); err != nil {
		return false, err
	}
	switch {
	case errors.Is(applyErr, RetryLater):
		return r.retry(ctx, tx, row, now, applyErr, outcome)
	case errors.Is(applyErr, NeedsMessage) && msg.Repair == nil:
		claim := now.Add(republishClaim)
		*replays = append(*replays, replayPublish{row: row, envelope: replayEnvelope(msg), claim: claim})
		return false, claimRepublish(ctx, tx, row.key, claim)
	case errors.Is(applyErr, NeedsMessage):
		// A repair answer is no delivery a replay message could stand for: it waits as a RetryLater
		// does (ledger: a parked repair answer whose handler needs a hold).
		return r.retry(ctx, tx, row, now, applyErr, outcome)
	case poisonous(applyErr):
		outcome.Poisoned++
		return false, setParked(ctx, tx, row.key, ParkedPoison, applyErr)
	default:
		return false, applyErr
	}
}

// retry leaves row parked with attempts + 1, not_before its backoff after now and cause as its last
// error; a row whose MaxReplayAttempts attempts are spent is parked poison with cause instead.
func (r *Replayer) retry(ctx context.Context, tx pgx.Tx, row parkedRow, now time.Time, cause error, outcome *ReplayOutcome) (bool, error) {
	if row.attempts >= MaxReplayAttempts {
		outcome.Poisoned++
		return false, setParked(ctx, tx, row.key, ParkedPoison, cause)
	}
	outcome.Retried++
	_, err := tx.Exec(ctx, `update ci_event_parked set attempts = attempts + 1, not_before = $3, error = $4
		where stream_epoch = $1 and stream_seq = $2`,
		row.key.epoch, int64(row.key.seq), now.Add(replayBackoff(row.attempts)), storable(cause.Error()))
	return true, err
}

// setParked parks the row at key with reason and cause's text in place of no_handler: it is never
// replayed again.
func setParked(ctx context.Context, tx pgx.Tx, key parkedKey, reason string, cause error) error {
	_, err := tx.Exec(ctx, `update ci_event_parked set reason = $3, error = $4 where stream_epoch = $1 and stream_seq = $2`,
		key.epoch, int64(key.seq), reason, storable(cause.Error()))
	return err
}

// deleteParked deletes the row at key, replayed.
func deleteParked(ctx context.Context, tx pgx.Tx, key parkedKey) error {
	_, err := tx.Exec(ctx, `delete from ci_event_parked where stream_epoch = $1 and stream_seq = $2`, key.epoch, int64(key.seq))
	return err
}

// ReplayEnvelope is the replay message (D19's repair.replay form) of a parked delivery, from what its
// ci_event_parked row holds: its subject, its whole stored envelope, its pair and its publish time.
// It is what the replay publishes for a row whose handler answers NeedsMessage, built with no bus
// and no database. A row that is a repair answer, or whose envelope does not decode, is an error: a
// replay message stands for a delivery alone.
func ReplayEnvelope(subject string, envelope []byte, epoch int64, seq uint64, publishedAt time.Time) (contracts.Envelope, error) {
	msg, err := Decode(Raw{Subject: subject, Data: envelope, StreamEpoch: epoch, StreamSeq: seq, PublishedAt: publishedAt})
	if err != nil {
		return contracts.Envelope{}, err
	}
	if msg.Repair != nil {
		return contracts.Envelope{}, errors.New("cievents: a parked repair answer is no delivery a replay message stands for")
	}
	return replayEnvelope(msg), nil
}

// replayEnvelope is the replay message of msg, a parked delivery (D19's repair.replay form): its
// kind and repository, its delivery as its claim, its own pair and publish time, and its body, under
// the id replay:<kind>:<stream_epoch>:<stream_seq>.
func replayEnvelope(msg Message) contracts.Envelope {
	return contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: msg.Kind, Repo: deliveryRepo(msg), Reason: contracts.RepairReplay, Delivery: msg.ID,
		ReplayOf: &contracts.ReplayOf{PublishedAt: msg.PublishedAt, StreamEpoch: msg.StreamEpoch, StreamSeq: msg.StreamSeq},
		Body:     json.RawMessage(msg.Envelope.Payload),
		EventID:  msg.Envelope.EventID, TraceID: msg.Envelope.TraceID,
	})
}

// deliveryRepo is the owner/repo of a delivery: its body's repository.full_name, or, where the body
// names none (a marker), its subject's owner and repository tokens.
func deliveryRepo(msg Message) string {
	var body struct {
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
	}
	if json.Unmarshal([]byte(msg.Envelope.Payload), &body) == nil && strings.Contains(body.Repository.FullName, "/") {
		return body.Repository.FullName
	}
	var marker contracts.GithubCIMarker
	if json.Unmarshal([]byte(msg.Envelope.Payload), &marker) == nil && strings.Contains(marker.Repository, "/") {
		return marker.Repository
	}
	tokens := strings.Split(msg.Subject, ".")
	if len(tokens) >= 6 && tokens[0] == "notifications" && tokens[1] == "github" && tokens[4] == "ci" {
		return tokens[2] + "/" + tokens[3]
	}
	return ""
}

// Rederive runs, for each kind of registry, the Rederive of each handler whose version is above the
// version ci_event_projections records for the kind, once, and then records the kind's highest
// version (D6: the version gates only Rederive; replay never depends on it).
func Rederive(ctx context.Context, pool *store.Pool, registry *Registry) error {
	recorded := map[string]int{}
	rows, err := pool.Query(ctx, `select kind, version from ci_event_projections`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var kind string
		var version int
		if err := rows.Scan(&kind, &version); err != nil {
			rows.Close()
			return err
		}
		recorded[kind] = version
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, kind := range slices.Sorted(maps.Keys(registry.handlersByKind())) {
		highest := 0
		for _, handler := range registry.Handlers(kind) {
			highest = max(highest, handler.Version)
			if handler.Version > recorded[kind] && handler.Rederive != nil {
				if err := handler.Rederive(ctx, pool); err != nil {
					return fmt.Errorf("cievents: rederive %s's %s at version %d: %w", kind, handler.Effect, handler.Version, err)
				}
			}
		}
		if highest > recorded[kind] {
			if _, err := pool.Exec(ctx, `insert into ci_event_projections (kind, version, applied_at) values ($1, $2, now())
				on conflict (kind) do update set version = excluded.version, applied_at = excluded.applied_at`, kind, highest); err != nil {
				return err
			}
		}
	}
	return nil
}

// handlersByKind is a copy of the registry's handlers by kind.
func (r *Registry) handlersByKind() map[string][]Handler {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return maps.Clone(r.handlers)
}
