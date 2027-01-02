package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/dispatch/text/nuljson"
	"github.com/sjawhar/envoy/roleresolution"
)

type keptAnswerForwardReader interface {
	ReadKeptAnswerForward(context.Context, bus.KeptAnswerForward) (bus.StoredMessage, error)
}

func (o *Outbox) passKeptAnswerForwards(ctx context.Context, hold fence) (bool, error) {
	if o.keptAnswerForwards == nil || ctx.Err() != nil || o.pastDeadline(hold) {
		return false, nil
	}
	readFull, readErr := o.readKeptAnswerNotices(ctx, hold)
	checkedFull, checkErr := o.checkKeptAnswerForwards(ctx, hold)
	return readFull || checkedFull, errors.Join(readErr, checkErr)
}

func (o *Outbox) readKeptAnswerNotices(ctx context.Context, hold fence) (bool, error) {
	var after int64
	var cursorStream string
	err := o.deps.Store.Pool.QueryRow(ctx, `
		select coalesce(answer_forward_sequence, 0), coalesce(answer_forward_stream_id, '') from outbox_kept_expiry_cursor
	`).Scan(&after, &cursorStream)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("read kept answer forward cursor: %w", err)
	}
	stream := &o.keptAnswerStream
	previous := stream.id
	if err := stream.refresh(ctx, o.deps.KeptLanes, cursorStream != "" && cursorStream != stream.id); err != nil {
		return false, err
	}
	if cursorStream != stream.id {
		after = 0
	}
	if previous != stream.id {
		stream.searched = bus.KeptSearch{}
	}
	for range batchSize {
		if ctx.Err() != nil || o.pastDeadline(hold) {
			return false, nil
		}
		stored, searched, err := o.deps.KeptLanes.NextKeptMessage(ctx, bus.KeptAnswerForwardSubject, uint64(after), stream.searched)
		further := searched.Through != stream.searched.Through
		stream.searched = searched
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return false, nil
		}
		if err != nil {
			if further && ctx.Err() == nil && !errors.Is(err, bus.ErrUnreadableSubject) {
				return true, nil
			}
			return false, fmt.Errorf("read kept answer notices after %d: %w", after, err)
		}
		if err := o.saveKeptAnswerNotice(ctx, stream.id, stored); err != nil {
			return false, err
		}
		after = int64(stored.Sequence)
	}
	return true, nil
}

func (o *Outbox) saveKeptAnswerNotice(ctx context.Context, stream string, stored bus.StoredMessage) error {
	var notice bus.KeptAnswerForward
	decode := json.Unmarshal(stored.Data, &notice)
	_, _, hasNul := nuljson.NulInJSON("", stored.Data)
	valid := decode == nil && !hasNul && stored.Subject == bus.KeptAnswerForwardSubject && validKeptAnswerNotice(notice, stored.Sequence)
	if !valid {
		slog.Warn("dispatch outbox: ignoring an invalid kept answer forward notice", "sequence", stored.Sequence)
	}
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	return inHolderTransaction(ctx, o.deps, o.instance, fmt.Sprintf("kept answer notice %d", stored.Sequence), func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
		if valid {
			if _, err := tx.Exec(ctx, `
				insert into outbox_kept_answer_forwards (stream_id, sequence, noticed_at, notice)
				values ($1, $2, $3, $4) on conflict (stream_id, sequence) do nothing
			`, stream, int64(stored.Sequence), stored.Time, notice); err != nil {
				return holderWrite{}, err
			}
		}
		_, err := tx.Exec(ctx, `
			insert into outbox_kept_expiry_cursor (id, sequence, stream_id, answer_forward_sequence, answer_forward_stream_id)
			values (true, 0, $1, $2, $1) on conflict (id) do update set
				answer_forward_sequence = case when outbox_kept_expiry_cursor.answer_forward_stream_id = excluded.answer_forward_stream_id
					then greatest(outbox_kept_expiry_cursor.answer_forward_sequence, excluded.answer_forward_sequence)
					else excluded.answer_forward_sequence end,
				answer_forward_stream_id = excluded.answer_forward_stream_id
		`, stream, int64(stored.Sequence))
		return holderWrite{}, err
	})
}

func validKeptAnswerNotice(n bus.KeptAnswerForward, sequence uint64) bool {
	id, err := strconv.ParseInt(n.SourceEventID, 10, 64)
	_, session := bus.SessionConsumerName(n.Session)
	return err == nil && id > 0 && n.KeptSequence > 0 && n.KeptSequence < sequence && n.KeepAttempt >= 0 &&
		len(n.Role) <= maxNoticedRoleBytes && roleresolution.Valid(n.Role) && session && len(n.Session) <= store.MaxSessionIDBytes &&
		n.EnvelopeID != "" && n.DedupeKey != "" && n.ForwardKey != "" && n.ForwardID != "" && !strings.ContainsAny(n.ForwardID, "\r\n\x00")
}

type pendingKeptAnswerForward struct {
	stream   string
	sequence int64
	wroteAt  time.Time
	notice   bus.KeptAnswerForward
}

func (o *Outbox) checkKeptAnswerForwards(ctx context.Context, hold fence) (bool, error) {
	if o.keptAnswerStream.id == "" || ctx.Err() != nil || o.pastDeadline(hold) {
		return false, nil
	}
	rows, err := o.deps.Store.Pool.Query(ctx, `
		select stream_id, sequence, noticed_at, notice from outbox_kept_answer_forwards
		where next_read_at <= now() order by next_read_at, stream_id, sequence limit $1
	`, batchSize)
	if err != nil {
		return false, err
	}
	pending, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pendingKeptAnswerForward, error) {
		var next pendingKeptAnswerForward
		err := row.Scan(&next.stream, &next.sequence, &next.wroteAt, &next.notice)
		return next, err
	})
	if err != nil {
		return false, err
	}
	var failed error
	for _, next := range pending {
		if ctx.Err() != nil || o.pastDeadline(hold) {
			return false, failed
		}
		if err := o.checkKeptAnswerForward(ctx, next); err != nil {
			if errors.Is(err, errNotTheHolder) {
				return false, failed
			}
			failed = errors.Join(failed, fmt.Errorf("kept answer notice %d: %w", next.sequence, err))
		}
	}
	return len(pending) == batchSize, failed
}

func (o *Outbox) checkKeptAnswerForward(ctx context.Context, next pendingKeptAnswerForward) error {
	notice := next.notice
	stale := next.stream != o.keptAnswerStream.id || time.Since(next.wroteAt) >= contracts.DeliveryDuplicateWindow
	var confirmed bool
	var err error
	if !stale {
		confirmed, err = o.verifyKeptAnswerForward(ctx, next)
	}
	// A broken read or a forward not yet seen must not keep later notices behind this one.
	record, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	writeErr := inHolderTransaction(record, o.deps, o.instance, fmt.Sprintf("kept answer forward %d", next.sequence), func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
		if confirmed {
			id, _ := strconv.ParseInt(notice.SourceEventID, 10, 64)
			typ, routed, err := routedEventToRole(ctx, tx, id, notice.Role)
			if err != nil {
				return holderWrite{}, err
			}
			if typ != model.AskAnswered.Type() || !routed {
				// The forward can land before Dispatch settles the keep.
				confirmed = false
			} else {
				if err := recordKeptAnswerHolder(ctx, tx, id, notice.Role, notice.Session); err != nil {
					return holderWrite{}, err
				}
			}
		}
		if confirmed || stale {
			_, err := tx.Exec(ctx, `delete from outbox_kept_answer_forwards where stream_id = $1 and sequence = $2`, next.stream, next.sequence)
			return holderWrite{}, err
		}
		_, err := tx.Exec(ctx, `
			update outbox_kept_answer_forwards set next_read_at = now() +
				case when noticed_at < now() - interval '15 minutes' then interval '5 minutes' else interval '10 seconds' end
			where stream_id = $1 and sequence = $2
		`, next.stream, next.sequence)
		return holderWrite{}, err
	})
	return errors.Join(err, writeErr)
}

func recordKeptAnswerHolder(ctx context.Context, tx pgx.Tx, eventID int64, role, session string) error {
	if _, err := tx.Exec(ctx, `
		update event_recipients set holders = array_append(holders, $3)
		where event_id = $1 and addressee_kind = 'role' and addressee = $2
		  and array_position(holders, $3) is null
	`, eventID, role, session); err != nil {
		return err
	}
	return queueLateTakeBack(ctx, tx, eventID, session)
}

func (o *Outbox) verifyKeptAnswerForward(ctx context.Context, next pendingKeptAnswerForward) (bool, error) {
	n := next.notice
	read, cancel := clock.WithShownTimeout(o.clock, ctx, probeTimeout)
	forward, err := o.keptAnswerForwards.ReadKeptAnswerForward(read, n)
	cancel()
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var item contracts.Envelope
	session, _ := subjectnames.AgentSession(forward.Subject)
	if session != n.Session || forward.MsgID != n.ForwardID || json.Unmarshal(forward.Data, &item) != nil || item.Source != "dispatch" ||
		item.SourceEventID != n.SourceEventID || item.EventID != n.EnvelopeID || item.DedupeKey != n.ForwardKey {
		return false, nil
	}
	// The expiry validator also handles a verified copy whose original kept frame aged out.
	why, err := noticedCopy(ctx, o.deps.KeptLanes, bus.StoredMessage{Sequence: uint64(next.sequence)}, bus.KeptCopyExpiry{
		Role: n.Role, SourceEventID: n.SourceEventID, EventID: n.EnvelopeID, DedupeKey: n.DedupeKey,
		Sequence: n.KeptSequence, Attempt: n.KeepAttempt,
	})
	return err == nil && why == "", err
}
