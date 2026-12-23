package mergebotstore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ApplyRunnerEvent applies one message of the stream whose identity (bus.StreamIDMetadataKey) is
// streamID, under the durable's position lock, which it holds before its transaction begins
// (runnerPositionKey). The handler's writes, the event's identity and the position commit
// together; an event at or below the position, or one already applied, changes nothing. A position
// that names another stream counts as 0 (lockRunnerPosition).
func (s *Store) ApplyRunnerEvent(ctx context.Context, streamID string, sequence uint64, runID, event string, apply func(context.Context, pgx.Tx) error) (bool, error) {
	if streamID == "" || sequence == 0 || sequence > math.MaxInt64 || runID == "" || event == "" || apply == nil {
		return false, fmt.Errorf("apply runner event: invalid stream, sequence, identity or handler")
	}
	tx, err := s.pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldKeys(runnerPositionKey()))
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	position, err := lockRunnerPosition(ctx, tx, streamID)
	if err != nil {
		return false, err
	}
	if int64(sequence) <= position.sequence {
		return false, nil
	}
	inserted, err := tx.Exec(ctx, `insert into merge_bot_runner_events (run_id, event) values ($1, $2) on conflict do nothing`, runID, event)
	if err != nil {
		return false, err
	}
	if inserted.RowsAffected() == 0 {
		// A repeat changes nothing; a set back is kept, so it is logged once.
		if position.setBack {
			return false, position.commit(ctx, tx, streamID)
		}
		return false, nil
	}
	if err := apply(ctx, tx); err != nil {
		return false, err
	}
	if err := position.move(ctx, tx, sequence); err != nil {
		return false, err
	}
	if err := position.commit(ctx, tx, streamID); err != nil {
		return false, err
	}
	return true, nil
}

// CountRunnerEventFailure counts one failed apply, in its decode or a handler, of the message at
// sequence of the stream streamID, and answers its count. Every reader of the durable, on every
// Dispatch replica, counts in the durable's one row, so they share the poison bound. With one message
// in flight (MaxAckPending 1) one row is enough: another sequence or stream starts the count again.
func (s *Store) CountRunnerEventFailure(ctx context.Context, streamID string, sequence uint64) (int, error) {
	if streamID == "" || sequence == 0 || sequence > math.MaxInt64 {
		return 0, fmt.Errorf("count runner event failure: invalid stream or sequence")
	}
	var failures int
	err := s.pool.QueryRow(ctx, `insert into merge_bot_runner_event_failures as t (durable, stream_id, stream_sequence, failures)
		values ($1, $2, $3, 1)
		on conflict (durable) do update set
			failures = case when t.stream_id = excluded.stream_id and t.stream_sequence = excluded.stream_sequence then t.failures + 1 else 1 end,
			stream_id = excluded.stream_id,
			stream_sequence = excluded.stream_sequence
		returning failures`, bus.DispatchMergeBotRunnerDurable, streamID, int64(sequence)).Scan(&failures)
	return failures, err
}

// ParkRunnerEvent records a message of the stream streamID whose apply failed, with its subject, its
// payload, its delivery count and its last error, and moves the durable's position to it, in one
// transaction that holds the position's key from before it begins (runnerPositionKey): the events
// behind it are read on, and a redelivery of it is at or below the position. A message at or below
// the position is parked already or applied, and records nothing.
func (s *Store) ParkRunnerEvent(ctx context.Context, streamID string, sequence uint64, subject string, payload []byte, lastError string, deliveries uint64) error {
	if streamID == "" || sequence == 0 || sequence > math.MaxInt64 || subject == "" || lastError == "" || deliveries == 0 || deliveries > math.MaxInt64 {
		return fmt.Errorf("park runner event: invalid stream, sequence, subject, error or deliveries")
	}
	tx, err := s.pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldKeys(runnerPositionKey()))
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	position, err := lockRunnerPosition(ctx, tx, streamID)
	if err != nil {
		return err
	}
	if int64(sequence) <= position.sequence {
		return nil
	}
	if _, err := tx.Exec(ctx, `insert into merge_bot_runner_events_parked (stream_id, stream_sequence, subject, payload, last_error, deliveries)
		values ($1, $2, $3, $4, $5, $6) on conflict do nothing`, streamID, int64(sequence), subject, payload, lastError, int64(deliveries)); err != nil {
		return err
	}
	if err := position.move(ctx, tx, sequence); err != nil {
		return err
	}
	return position.commit(ctx, tx, streamID)
}

// ParkedRunnerEvent answers the subject and payload of the message parked at sequence of the stream
// streamID.
func (s *Store) ParkedRunnerEvent(ctx context.Context, streamID string, sequence uint64) (string, []byte, error) {
	if streamID == "" || sequence == 0 || sequence > math.MaxInt64 {
		return "", nil, fmt.Errorf("read parked runner event: invalid stream or sequence")
	}
	var subject string
	var payload []byte
	err := s.pool.QueryRow(ctx, `select subject, payload from merge_bot_runner_events_parked where stream_id = $1 and stream_sequence = $2`,
		streamID, int64(sequence)).Scan(&subject, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, fmt.Errorf("no runner event is parked at sequence %d of stream %s", sequence, streamID)
	}
	return subject, payload, err
}

// ReplayParkedRunnerEvent applies the message parked at sequence of the stream streamID, whose
// identity is (runID, event), in one transaction that holds the position's key from before it
// begins (runnerPositionKey), as an apply's does, so its write of the identity row waits for no
// apply inside it: it removes the parked row, which a concurrent replay then finds gone, writes the
// identity row, and runs apply. A failed apply leaves the row parked. An identity applied already
// writes nothing but the row's removal, and answers false.
func (s *Store) ReplayParkedRunnerEvent(ctx context.Context, streamID string, sequence uint64, runID, event string, apply func(context.Context, pgx.Tx) error) (bool, error) {
	if streamID == "" || sequence == 0 || sequence > math.MaxInt64 || runID == "" || event == "" || apply == nil {
		return false, fmt.Errorf("replay parked runner event: invalid stream, sequence, identity or handler")
	}
	tx, err := s.pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldKeys(runnerPositionKey()))
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	removed, err := tx.Exec(ctx, `delete from merge_bot_runner_events_parked where stream_id = $1 and stream_sequence = $2`, streamID, int64(sequence))
	if err != nil {
		return false, err
	}
	if removed.RowsAffected() == 0 {
		return false, fmt.Errorf("no runner event is parked at sequence %d of stream %s", sequence, streamID)
	}
	inserted, err := tx.Exec(ctx, `insert into merge_bot_runner_events (run_id, event) values ($1, $2) on conflict do nothing`, runID, event)
	if err != nil {
		return false, err
	}
	if inserted.RowsAffected() == 0 {
		return false, tx.Commit(ctx)
	}
	if err := apply(ctx, tx); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// runnerPosition is the durable's position as a transaction locked it: its sequence in the stream
// the transaction applies, and, when the row named another stream, that stream and its sequence.
type runnerPosition struct {
	sequence    int64
	setBack     bool
	oldSequence int64
	oldStream   string
}

// runnerPositionKey admits the writes of the durable's position row
// (merge_bot_runner_event_positions) and of the identity rows an apply writes: an apply
// (ApplyRunnerEvent), a park (ParkRunnerEvent) and a replay of a parked message
// (ReplayParkedRunnerEvent) each hold it before their transaction begins, so none waits inside its
// transaction for another's.
func runnerPositionKey() store.AdvisoryKey {
	return store.AdvisoryKey{
		What:    "the merge bot runner events' position",
		Session: `select pg_advisory_lock(hashtext('merge_bot_runner_event_positions:' || $1))`,
		Xact:    `select pg_advisory_xact_lock(hashtext('merge_bot_runner_event_positions:' || $1))`,
		Unlock:  `select pg_advisory_unlock(hashtext('merge_bot_runner_event_positions:' || $1))`,
		Args:    []any{bus.DispatchMergeBotRunnerDurable},
	}
}

// lockRunnerPosition locks the durable's position in tx, creating it at 0 in the stream streamID
// when it has none. The position counts in one stream. A stream created again numbers its messages
// from 1, below a position of the stream before it, where a compare with that position would
// acknowledge each of its messages unapplied and say nothing. So a position that names another
// stream counts as 0 and is rewritten with streamID in tx, and commit logs one Error line, as the
// outbox's expiry notices' cursor does (outbox keptExpiryStart).
func lockRunnerPosition(ctx context.Context, tx pgx.Tx, streamID string) (runnerPosition, error) {
	if _, err := tx.Exec(ctx, `insert into merge_bot_runner_event_positions (durable, stream_sequence, stream_id)
		values ($1, 0, $2) on conflict (durable) do nothing`, bus.DispatchMergeBotRunnerDurable, streamID); err != nil {
		return runnerPosition{}, err
	}
	var p runnerPosition
	var stream string
	if err := tx.QueryRow(ctx, `select stream_sequence, stream_id from merge_bot_runner_event_positions where durable = $1 for update`,
		bus.DispatchMergeBotRunnerDurable).Scan(&p.sequence, &stream); err != nil {
		return runnerPosition{}, err
	}
	if stream == streamID {
		return p, nil
	}
	if _, err := tx.Exec(ctx, `update merge_bot_runner_event_positions set stream_sequence = 0, stream_id = $2 where durable = $1`,
		bus.DispatchMergeBotRunnerDurable, streamID); err != nil {
		return runnerPosition{}, err
	}
	return runnerPosition{setBack: true, oldSequence: p.sequence, oldStream: stream}, nil
}

// move sets the position to sequence in tx.
func (p runnerPosition) move(ctx context.Context, tx pgx.Tx, sequence uint64) error {
	_, err := tx.Exec(ctx, `update merge_bot_runner_event_positions set stream_sequence = $2 where durable = $1`,
		bus.DispatchMergeBotRunnerDurable, int64(sequence))
	return err
}

// commit commits tx, and then logs a set back of the position to the stream streamID.
func (p runnerPosition) commit(ctx context.Context, tx pgx.Tx, streamID string) error {
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if p.setBack {
		slog.Error("merge bot runner events: the stored position counts in a stream created again since; it is set back to this stream's start",
			"durable", bus.DispatchMergeBotRunnerDurable, "position", p.oldSequence, "position_stream_id", p.oldStream, "stream_id", streamID)
	}
	return nil
}
