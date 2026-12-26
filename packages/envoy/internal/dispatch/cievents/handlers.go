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

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Message struct {
	Subject     string
	Kind        string
	StreamEpoch int64
	StreamSeq   uint64
	PublishedAt time.Time
	ID          string
	Envelope    contracts.Envelope
	Repair      *contracts.CIRepair
	LaneControl *contracts.CILaneControl
	Receipt     *contracts.GitHubCIReceipt
	Replayed    bool
	CanHold     func() bool
	AfterCommit func(func(h HeldMessage))
}

// Applied is what one handler's apply changed: the head (lower(repo) as the payload names it, and the
// commit) whose record it wrote, and whether any stored fact changed. Lane says the apply changed
// the CI lane itself, an activation or a suspension (LaneControlHandler), which decides whether any
// head reads whole, so every head's answer may change though no fact of it did.
type Applied struct {
	Repo, SHA       string
	Changed         bool
	Lane            bool
	evidenceChanged bool
}

// EvidenceChanged includes record writes that can change window coverage without changing a check's state.
func (a Applied) EvidenceChanged() bool { return a.Changed || a.evidenceChanged }

type Handler struct {
	Kind, Effect string
	Version      int
	Apply        func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error)
	Rederive     func(ctx context.Context, pool *store.Pool) error
	Lock         func(ctx context.Context, tx pgx.Tx, msgs []Message) error
}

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

var ErrPoison = errors.New("cievents: a CI-lane message no retry can apply")

var ErrNoHandler = errors.New("cievents: no handler for the message's kind in this build")

var Held = errors.New("cievents: the handler holds the message")

var RetryLater = errors.New("cievents: hold the message later")

var NeedsMessage = errors.New("cievents: the handler needs a live message to hold")

type HeldMessage struct {
	Ack          func() error
	NakWithDelay func(time.Duration) error
	InProgress   func() error
	StreamSeq    uint64
	StreamTime   time.Time
}

const MaxHeld = 500

type Registry struct {
	mu       sync.RWMutex
	handlers map[string][]Handler
}

func NewRegistry(handlers ...Handler) *Registry {
	r := &Registry{handlers: map[string][]Handler{}}
	for _, h := range handlers {
		r.Register(h)
	}
	return r
}

func (r *Registry) Register(h Handler) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handlers[h.Kind] = append(r.handlers[h.Kind], h)
}

func (r *Registry) Handlers(kind string) []Handler {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.handlers[kind])
}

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

func Register(h Handler) { defaultRegistry.Register(h) }

func Default() *Registry { return defaultRegistry }

const ReplayBatchSize = 100

const MaxReplayAttempts = 24

func replayBackoff(attempts int) time.Duration {
	if attempts >= 6 {
		return time.Hour
	}
	return min(time.Minute<<attempts, time.Hour)
}

type Replayer struct {
	registry *Registry
	publish  func(ctx context.Context, item contracts.Envelope) error

	mu       sync.Mutex
	attempts map[string]int
}

type parkedKey struct {
	epoch int64
	seq   uint64
}

func NewReplayer(registry *Registry, publish func(ctx context.Context, item contracts.Envelope) error) *Replayer {
	return &Replayer{registry: registry, publish: publish, attempts: map[string]int{}}
}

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

func (r *Replayer) Attempts() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.attempts)
}

type ReplayOutcome struct {
	Rows        int
	Applied     map[string]int
	Retried     int
	Poisoned    int
	Republished int
}

type parkedRow struct {
	key       parkedKey
	kind      string
	subject   string
	payload   string
	published time.Time
	attempts  int
}

// Batch replays up to ReplayBatchSize due rows at now in one transaction of pool, and marks owed in
// it the check states of the issues at each head the rows changed (MarkOwed). An error other than a
// row's own (RetryLater, NeedsMessage, ErrPoison, a data or integrity error) rolls the whole batch
// back, leaving every row as it was.
func (r *Replayer) Batch(ctx context.Context, pool *store.Pool, now time.Time) (ReplayOutcome, error) {
	outcome := ReplayOutcome{Applied: map[string]int{}}
	kinds := r.registry.Kinds()
	if len(kinds) == 0 {
		return outcome, nil
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return outcome, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	parked, err := dueRows(ctx, tx, kinds, now)
	if err != nil {
		return outcome, err
	}
	outcome.Rows = len(parked)
	var applied []Applied
	for _, row := range parked {
		if _, err := r.replayRow(ctx, tx, row, now, &outcome, &applied); err != nil {
			return outcome, err
		}
	}
	if err := MarkOwed(ctx, tx, applied); err != nil {
		return outcome, err
	}
	return outcome, tx.Commit(ctx)
}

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

func (r *Replayer) replayRow(ctx context.Context, tx pgx.Tx, row parkedRow, now time.Time, outcome *ReplayOutcome, applied *[]Applied) (waiting bool, err error) {
	msg, err := Decode(Raw{
		Stream:  parkedStream(row.subject),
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
	changed, _, applyErr := applyHandlers(ctx, savepoint, r.registry.Handlers(row.kind), msg, nil)
	if applyErr == nil {
		if err := finishReceipt(ctx, savepoint, msg, changed); err != nil {
			return false, err
		}
		if err := savepoint.Commit(ctx); err != nil {
			return false, err
		}
		*applied = append(*applied, changed...)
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
		if err := r.publish(ctx, replayEnvelope(msg)); err != nil {
			return r.retry(ctx, tx, row, now, fmt.Errorf("publish the row again as a replay message: %w", err), outcome)
		}
		outcome.Republished++
		return false, deleteParked(ctx, tx, row.key)
	case errors.Is(applyErr, NeedsMessage):
		return r.retry(ctx, tx, row, now, applyErr, outcome)
	case poisonous(applyErr):
		outcome.Poisoned++
		return false, setParked(ctx, tx, row.key, ParkedPoison, applyErr)
	default:
		return false, applyErr
	}
}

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

func setParked(ctx context.Context, tx pgx.Tx, key parkedKey, reason string, cause error) error {
	_, err := tx.Exec(ctx, `update ci_event_parked set reason = $3, error = $4 where stream_epoch = $1 and stream_seq = $2`,
		key.epoch, int64(key.seq), reason, storable(cause.Error()))
	return err
}

func deleteParked(ctx context.Context, tx pgx.Tx, key parkedKey) error {
	_, err := tx.Exec(ctx, `delete from ci_event_parked where stream_epoch = $1 and stream_seq = $2`, key.epoch, int64(key.seq))
	return err
}

func ReplayEnvelope(subject string, envelope []byte, epoch int64, seq uint64, publishedAt time.Time) (contracts.Envelope, error) {
	msg, err := Decode(Raw{Stream: parkedStream(subject), Subject: subject, Data: envelope, StreamEpoch: epoch, StreamSeq: seq, PublishedAt: publishedAt})
	if err != nil {
		return contracts.Envelope{}, err
	}
	if msg.Repair != nil || msg.Receipt != nil {
		return contracts.Envelope{}, errors.New("cievents: a parked repair answer or receipt cannot be replayed as a delivery")
	}
	return replayEnvelope(msg), nil
}

func replayEnvelope(msg Message) contracts.Envelope {
	return contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: msg.Kind, Repo: deliveryRepo(msg), Reason: contracts.RepairReplay, Delivery: msg.ID,
		ReplayOf: &contracts.ReplayOf{PublishedAt: msg.PublishedAt, StreamEpoch: msg.StreamEpoch, StreamSeq: msg.StreamSeq},
		Body:     json.RawMessage(msg.Envelope.Payload),
		EventID:  msg.Envelope.EventID, TraceID: msg.Envelope.TraceID,
	})
}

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
	if rest, ok := strings.CutPrefix(msg.Subject, cievidence.CopiesSubjectPrefix); ok {
		owner, tail, _ := strings.Cut(rest, ".")
		repo, _, _ := strings.Cut(tail, ".")
		if owner != "" && repo != "" {
			return owner + "/" + repo
		}
	}
	tokens := strings.Split(msg.Subject, ".")
	if len(tokens) >= 6 && tokens[0] == "notifications" && tokens[1] == "github" && tokens[4] == "ci" {
		return tokens[2] + "/" + tokens[3]
	}
	return ""
}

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

func (r *Registry) handlersByKind() map[string][]Handler {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return maps.Clone(r.handlers)
}
