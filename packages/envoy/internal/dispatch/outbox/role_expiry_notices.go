//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7347
//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7347
package outbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire"
)

const keptExpiryNotices = bus.KeptExpiredSubjectPrefix + ">"

// keptNoticeReader is one of the outbox's reads of the notices the listeners store in the stream:
// the subjects its notices are stored under (prefix, then the role) and their filter, the table of
// its one-row cursor, the words its log lines and its counter name it by, the kind of note a
// stretch it passes unread becomes, and how it records one notice, which calls advance in its
// holder transaction so the cursor moves past that notice with what the notice wrote.
type keptNoticeReader struct {
	prefix  string
	filter  string
	cursor  string
	name    string
	notices string
	a       string
	unread  string
	record  func(ctx context.Context, deps Deps, instance uuid.UUID, stored bus.StoredMessage, streamID string, advance func(context.Context, pgx.Tx) error) error
}

var (
	keptExpiryReader = keptNoticeReader{
		prefix: bus.KeptExpiredSubjectPrefix, filter: keptExpiryNotices, cursor: "outbox_kept_expiry_cursor", name: "expiry",
		notices: "expiry notices", a: "an expiry notice", unread: kindExpiryUnread, record: recordKeptExpiry,
	}
	keptGivenUpReader = keptNoticeReader{
		prefix: bus.KeptGivenUpSubjectPrefix, filter: bus.KeptGivenUpSubjectPrefix + ">", cursor: "outbox_kept_given_up_cursor", name: "given_up",
		notices: "given-up notices", a: "a given-up notice", unread: kindGivenUpUnread, record: recordKeptGivenUp,
	}
)

// readKeptNotices reads reader's notices from past its cursor, at most batchSize of them. No read
// starts below the read floor: a read by subject loads every block from its start to its next
// match under the stream's read lock, and every publish to the stream waits behind it. So a cursor
// below the floor first passes the stretch up to the floor unread (passUnread). A read that finds
// no notice moves the cursor to the stream's last sequence as last read, which it read past, so
// the next read starts there and not at the last notice.
func (o *Outbox) readKeptNotices(ctx context.Context, hold fence, reader keptNoticeReader) (full, failed bool) {
	deps, instance, stream := o.deps, o.instance, &o.keptStream
	if deps.KeptLanes == nil || ctx.Err() != nil || o.pastDeadline(hold) {
		return false, false
	}
	after, proceed, failed := reader.start(ctx, deps, instance, stream)
	if !proceed {
		return false, failed
	}
	if stream.floored && after+1 < stream.floor {
		if err := reader.passUnread(ctx, deps, instance, *stream, after); err != nil {
			return false, reader.failed(ctx, err, "pass a stretch of the "+reader.notices+" unread", after)
		}
		after = stream.floor - 1
	}
	for range batchSize {
		stored, err := deps.KeptLanes.NextStoredMessage(ctx, reader.filter, after+1)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			if stream.last <= after {
				return false, false
			}
			err := inHolderTransaction(ctx, deps, instance, func(tx pgx.Tx) ([]model.Event, error) {
				return nil, reader.advance(ctx, tx, stream.last, stream.id, &stream.lastAt)
			})
			return false, err != nil && reader.failed(ctx, err, "move the "+reader.notices+"' cursor past the stream's last sequence", stream.last)
		}
		if err != nil {
			return false, reader.failed(ctx, err, "read the "+reader.notices, after)
		}
		advance := func(ctx context.Context, tx pgx.Tx) error {
			return reader.advance(ctx, tx, stored.Sequence, stream.id, &stored.Time)
		}
		if err := reader.record(ctx, deps, instance, stored, stream.id, advance); err != nil {
			return false, reader.failed(ctx, err, "record "+reader.a, stored.Sequence)
		}
		after = stored.Sequence
	}
	return true, false
}

// failed logs err, the failure of what at sequence, and reports whether it failed the read: a
// hold that is no longer this process's leaves the notices to the hold's next pass.
func (reader keptNoticeReader) failed(ctx context.Context, err error, what string, sequence uint64) bool {
	if errors.Is(err, errNotTheHolder) {
		slog.Warn("dispatch outbox: the publisher hold is no longer this process's, so the "+reader.notices+" are left to the hold's next pass",
			"sequence", sequence)
		return false
	}
	if !lostToContextEnd(ctx, err) {
		slog.Error("dispatch outbox: "+what, "sequence", sequence, "error", err)
	}
	return true
}

// keptUnreadSubjectSpacing is the least time between two of passUnread's reads of a subject's
// last message: each loads one block under the stream's read lock, and a stretch passed unread
// can have one for each role whose notices the stream holds.
const keptUnreadSubjectSpacing = 200 * time.Millisecond

// passUnread passes the stretch of the stream from past the cursor after to below the read floor
// unread: it notes the stretch for each role whose notices of reader's kind the stream holds at or
// past the stretch's start, which the stretch may hold, and moves the cursor to the end of the
// stretch, in one holder transaction, then counts the stretch and logs it. The roles come from the
// stream's per-subject index and each subject's last message, read keptUnreadSubjectSpacing apart,
// which load no block of the stretch.
func (reader keptNoticeReader) passUnread(ctx context.Context, deps Deps, instance uuid.UUID, stream keptStreamRead, after uint64) error {
	from, through := after+1, stream.floor-1
	subjects, err := deps.KeptLanes.StoredSubjects(ctx, stream.id, stream.last, reader.filter)
	if err != nil {
		return fmt.Errorf("list the subjects of the %s: %w", reader.notices, err)
	}
	var held []string
	read := false
	for _, subject := range subjects {
		role, ok := strings.CutPrefix(subject, reader.prefix)
		if !ok || !roles.Valid(role) {
			continue
		}
		if read {
			spaced := time.NewTimer(keptUnreadSubjectSpacing)
			select {
			case <-spaced.C:
			case <-ctx.Done():
				spaced.Stop()
				return ctx.Err()
			}
		}
		read = true
		last, err := deps.KeptLanes.LastStoredSequence(ctx, subject)
		if err != nil {
			return fmt.Errorf("read the last of role %s's %s: %w", role, reader.notices, err)
		}
		if last >= from {
			held = append(held, role)
		}
	}
	fromAt, err := storedTimeAt(ctx, deps.KeptLanes, from)
	if err != nil {
		return err
	}
	throughAt, err := storedTimeAt(ctx, deps.KeptLanes, through)
	if err != nil {
		return err
	}
	if err := inHolderTransaction(ctx, deps, instance, func(tx pgx.Tx) ([]model.Event, error) {
		for _, role := range held {
			if err := noteGivenUp(ctx, tx, givenUpNote{
				stream: stream.id, kind: reader.unread, notice: through, role: role,
				from: from, through: through, fromAt: fromAt, throughAt: throughAt,
			}); err != nil {
				return nil, err
			}
		}
		return nil, reader.advance(ctx, tx, through, stream.id, throughAt)
	}); err != nil {
		return err
	}
	deps.KeptNoticesUnread.Inc([2]string{"reader", reader.name})
	slog.Warn("dispatch outbox: passed a stretch of the stream unread for the "+reader.notices+", since it lies below the read floor; each role whose notices it may hold is told",
		"from", from, "through", through, "floor", stream.floor, "roles", held)
	return nil
}

func (reader keptNoticeReader) start(ctx context.Context, deps Deps, instance uuid.UUID, stream *keptStreamRead) (after uint64, proceed, failed bool) {
	var cursor int64
	var cursorStream string
	var standsSeq *int64
	var standsAt *time.Time
	err := deps.Store.Pool.QueryRow(ctx, `select sequence, stream_id, stands_sequence, stands_at from `+reader.cursor).
		Scan(&cursor, &cursorStream, &standsSeq, &standsAt)
	written := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: read the "+reader.notices+"' cursor", "error", err)
		}
		return 0, false, true
	}
	if err := stream.refresh(ctx, deps, written && cursorStream != stream.id); err != nil {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: read the stream's identity and read floor for the "+reader.notices+"' cursor", "error", err)
		}
		return 0, false, true
	}
	if !written {
		return 0, true, false
	}
	reason := "counts in a stream created again since"
	if cursorStream == stream.id {
		if stream.checked[reader.cursor].Equal(stream.at) {
			return uint64(cursor), true, false
		}
		stands, err := reader.stands(ctx, deps, *stream, uint64(cursor), standsSeq, standsAt)
		if err != nil {
			if !lostToContextEnd(ctx, err) {
				slog.Error("dispatch outbox: read back the message the "+reader.notices+"' cursor read past", "cursor", cursor, "error", err)
			}
			return 0, false, true
		}
		if stands {
			stream.checked[reader.cursor] = stream.at
			return uint64(cursor), true, false
		}
		reason = "no longer stands in the stream (it lies past the stream's last sequence, or the stream holds another message where the cursor read one: its sequences went back)"
	}
	tag, err := deps.Store.Pool.Exec(ctx, `
		update `+reader.cursor+` set sequence = 0, stream_id = $3, stands_sequence = null, stands_at = null
		where sequence = $1 and stream_id = $2
		  and exists (select 1 from duty_holds where name = $4 and holder = $5 and expires_at > now())
	`, cursor, cursorStream, stream.id, publisherHold, instance)
	if err != nil {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: set the "+reader.notices+"' cursor back to the stream's start", "error", err)
		}
		return 0, false, true
	}
	if tag.RowsAffected() == 0 {
		return 0, false, false
	}
	slog.Error("dispatch outbox: the "+reader.notices+"' cursor "+reason+"; it is set back to this stream's start, and its notices are read from the first it holds",
		"cursor", cursor, "cursor_stream_id", cursorStream, "stream_id", stream.id, "last", stream.last)
	stream.checked[reader.cursor] = stream.at
	return 0, true, false
}

// stands reports whether the stream still holds what a cursor at cursor read past: a cursor at or
// below the stream's last sequence whose message at standsSeq, when it names one, is stored at
// standsAt. A stream restored under the same identity numbers its messages again from below the
// cursor, so it ends before the cursor or holds another message there. A message the stream no
// longer holds left by age or deletion, which moves no sequence back, so it tells nothing.
// Postgres keeps standsAt to the microsecond.
func (reader keptNoticeReader) stands(ctx context.Context, deps Deps, stream keptStreamRead, cursor uint64, standsSeq *int64, standsAt *time.Time) (bool, error) {
	if cursor > stream.last {
		return false, nil
	}
	if standsSeq == nil || standsAt == nil || *standsSeq <= 0 {
		return true, nil
	}
	stored, err := deps.KeptLanes.StoredMessageAt(ctx, uint64(*standsSeq))
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return stored.Time.Truncate(time.Microsecond).Equal(standsAt.Truncate(time.Microsecond)), nil
}

// advance writes reader's cursor at seq in the stream streamID, within tx, with the store time of
// the message there (nil when the stream no longer holds it): past every notice through seq,
// never back within one stream.
func (reader keptNoticeReader) advance(ctx context.Context, tx pgx.Tx, seq uint64, streamID string, at *time.Time) error {
	_, err := tx.Exec(ctx, `
		insert into `+reader.cursor+` as c (id, sequence, stream_id, stands_sequence, stands_at) values (true, $1, $2, $1, $3)
		on conflict (id) do update set
			sequence = case when c.stream_id = excluded.stream_id and c.sequence > excluded.sequence
				then c.sequence else excluded.sequence end,
			stands_sequence = case when c.stream_id = excluded.stream_id and c.sequence > excluded.sequence
				then c.stands_sequence else excluded.stands_sequence end,
			stands_at = case when c.stream_id = excluded.stream_id and c.sequence > excluded.sequence
				then c.stands_at else excluded.stands_at end,
			stream_id = excluded.stream_id
	`, int64(seq), streamID, at)
	return err
}

// keptStreamRead is the stream as the expiry pass last read it, at at: its identity, its last
// sequence and that message's store time, and the read floor of the notices' reads, floored when
// the stream held a message. checked is, for each reader's cursor table, the read at which the
// reader last found its cursor standing in the stream (keptNoticeReader.stands).
type keptStreamRead struct {
	id      string
	last    uint64
	lastAt  time.Time
	floor   uint64
	floored bool
	at      time.Time
	checked map[string]time.Time
}

// refresh reads the stream again once keptExpiryReadEvery has passed since the last read, or at
// once when force is set. The last sequence is read before the floor, so a read that finds no
// notice after both has read past that sequence. A floor read up to keptExpiryReadEvery back lies
// below the floor now, so a read that starts there walks at most that much more of the stream.
func (r *keptStreamRead) refresh(ctx context.Context, deps Deps, force bool) error {
	if !force && !r.at.IsZero() && time.Since(r.at) < keptExpiryReadEvery {
		return nil
	}
	id, last, lastAt, err := deps.KeptLanes.StreamEnd(ctx)
	if err != nil {
		return err
	}
	floor, _, floored, err := deps.KeptLanes.ReadFloor(ctx, cmp.Or(deps.keptFloorAge, bus.KeptReadFloorAge), cmp.Or(deps.keptFloorBytes, bus.KeptReadFloorBytes))
	if err != nil {
		return err
	}
	*r = keptStreamRead{id: id, last: last, lastAt: lastAt, floor: floor, floored: floored, at: time.Now(), checked: map[string]time.Time{}}
	return nil
}

func recordKeptExpiry(ctx context.Context, deps Deps, instance uuid.UUID, stored bus.StoredMessage, _ string, advance func(context.Context, pgx.Tx) error) error {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	var notice bus.KeptCopyExpiry
	decodeErr := json.Unmarshal(stored.Data, &notice)
	kind := notice.CopyKind()
	var post listenerwire.DispatchPost
	var eventID int64
	var kindErr error
	switch kind {
	case bus.KeptCopyDispatchDelivery:
		post, _ = bus.ParseDispatchPostEventID(notice.SourceEventID)
	case bus.KeptCopyOutbox:
		eventID, kindErr = strconv.ParseInt(notice.SourceEventID, 10, 64)
	default:
		kindErr = fmt.Errorf("its dedupe key %q, its source event id %q and its keep_for %q name neither an outbox event's copy nor a delivery's", notice.DedupeKey, notice.SourceEventID, notice.KeepFor)
	}
	refusal := errors.Join(decodeErr, kindErr)
	switch {
	case refusal != nil:
	case !roles.Valid(notice.Role):
		refusal = fmt.Errorf("its role %q is no role name", notice.Role)
	case stored.Subject != bus.KeptExpiredSubject(notice.Role):
		refusal = fmt.Errorf("it was stored on %s, not on role %s's expiry subject", stored.Subject, notice.Role)
	default:
		reason, err := noticedCopy(ctx, deps.KeptLanes, stored, notice)
		if err != nil {
			return err
		}
		if reason != "" {
			refusal = errors.New(reason)
		}
	}
	return inHolderTransaction(ctx, deps, instance, func(tx pgx.Tx) ([]model.Event, error) {
		var appended []model.Event
		if refusal == nil {
			switch kind {
			case bus.KeptCopyDispatchDelivery:
				receipts, held, err := settleKeptDelivery(ctx, deps, tx, post, notice)
				if err != nil {
					return nil, err
				}
				if !held {
					refusal = fmt.Errorf("the store holds no delivery of the %s %s to role %s", post.Kind, post.ID, notice.Role)
				}
				appended = receipts
			case bus.KeptCopyOutbox:
				routed, err := routedToRole(ctx, tx, eventID, notice.Role)
				if err != nil {
					return nil, err
				}
				if !routed {
					refusal = fmt.Errorf("event %d was never routed to role %s", eventID, notice.Role)
				} else if appended, err = oneEvent(recordExpiry(ctx, deps, tx, eventID, notice)); err != nil {
					return nil, err
				}
			}
		}
		if refusal != nil {
			slog.Error("dispatch outbox: an expiry notice names no copy this outbox answers for on a role; it is passed over",
				"sequence", stored.Sequence, "subject", stored.Subject, "event_id", notice.EventID, "role", notice.Role,
				"copy_sequence", notice.Sequence, "error", refusal)
		}
		if err := advance(ctx, tx); err != nil {
			return nil, err
		}
		return appended, nil
	})
}

type keptDeliveryAttempts struct {
	owner       model.Event
	receiptType string
	fail        func(ctx context.Context, tx pgx.Tx, envelopeID, failure string) ([]settledAttempt, error)
}

type settledAttempt struct {
	attempt int
	payload any
}

func keptDeliveryAttemptsOf(ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, target string) (keptDeliveryAttempts, bool, error) {
	if post.Kind == listenerwire.DispatchPostComment {
		return keptCommentAttempts(ctx, tx, post, target)
	}
	return keptMessageAttempts(ctx, tx, post, target)
}

func keptCommentAttempts(ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, target string) (keptDeliveryAttempts, bool, error) {
	var owner model.Event
	var askID *string
	err := tx.QueryRow(ctx, `
		select issue_key, artifact_id::text, ask_id::text from comments
		where id = $1 and exists (select 1 from comment_deliveries where comment_id = $1 and target = $2)
	`, post.ID, target).Scan(&owner.IssueKey, &owner.ArtifactID, &askID)
	if errors.Is(err, pgx.ErrNoRows) {
		return keptDeliveryAttempts{}, false, nil
	}
	if err != nil {
		return keptDeliveryAttempts{}, false, err
	}
	return keptDeliveryAttempts{
		owner:       owner,
		receiptType: "comment.delivery",
		fail: func(ctx context.Context, tx pgx.Tx, envelopeID, failure string) ([]settledAttempt, error) {
			rows, err := tx.Query(ctx, `
				update comment_deliveries set state = 'failed', error = $4, envelope_id = null
				where comment_id = $1 and target = $2 and envelope_id = $3 and state = 'queued' and session_id is null and reply_id is null
				returning attempt, delivery, duplicate
			`, post.ID, target, envelopeID, failure)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, func(row pgx.CollectableRow) (settledAttempt, error) {
				payload := model.CommentDeliveryEventPayload{
					CommentID: post.ID, AskID: askID, Target: target, State: model.DeliveryStateFailed, Error: failure,
				}
				err := row.Scan(&payload.Attempt, &payload.Delivery, &payload.Duplicate)
				return settledAttempt{attempt: payload.Attempt, payload: payload}, err
			})
		},
	}, true, nil
}

func keptMessageAttempts(ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, target string) (keptDeliveryAttempts, bool, error) {
	var issueKey *string
	err := tx.QueryRow(ctx, `select issue_key from messages where id = $1 and target = $2`, post.ID, target).Scan(&issueKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return keptDeliveryAttempts{}, false, nil
	}
	if err != nil {
		return keptDeliveryAttempts{}, false, err
	}
	owner := model.Event{IssueKey: issueKey}
	if issueKey == nil {
		owner.Payload = model.MessageDeliveryEventPayload{Target: target}
	}
	return keptDeliveryAttempts{
		owner:       owner,
		receiptType: "message.delivery",
		fail: func(ctx context.Context, tx pgx.Tx, envelopeID, failure string) ([]settledAttempt, error) {
			rows, err := tx.Query(ctx, `
				update message_deliveries set state = 'failed', error = $3, envelope_id = null
				where message_id = $1 and envelope_id = $2 and state = 'queued' and session_id = '' and reply_id is null
				returning attempt, delivery, duplicate
			`, post.ID, envelopeID, failure)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, func(row pgx.CollectableRow) (settledAttempt, error) {
				payload := model.MessageDeliveryEventPayload{
					MessageID: post.ID, Target: target, State: model.DeliveryStateFailed, Error: failure,
				}
				err := row.Scan(&payload.Attempt, &payload.Delivery, &payload.Duplicate)
				return settledAttempt{attempt: payload.Attempt, payload: payload}, err
			})
		},
	}, true, nil
}

func settleKeptDelivery(ctx context.Context, deps Deps, tx pgx.Tx, post listenerwire.DispatchPost, notice bus.KeptCopyExpiry) ([]model.Event, bool, error) {
	attempts, held, err := keptDeliveryAttemptsOf(ctx, tx, post, "role:"+notice.Role)
	if err != nil || !held {
		return nil, false, err
	}
	if err := deps.Broker.LockOwners(ctx, tx, attempts.owner); err != nil {
		return nil, false, err
	}
	end := store.KeptDeliveryExpiry{EnvelopeID: notice.EventID, Role: notice.Role, PostKind: post.Kind, PostID: post.ID}
	if err := store.RecordKeptDeliveryExpiry(ctx, tx, end, notice.ForwardUnconfirmed); err != nil {
		return nil, false, fmt.Errorf("record the end of the copy %s of %s %s's delivery to role %s: %w", notice.EventID, post.Kind, post.ID, notice.Role, err)
	}
	settled, err := attempts.fail(ctx, tx, notice.EventID, model.KeptDeliveryExpiredError(notice.ForwardUnconfirmed))
	if err != nil {
		return nil, false, err
	}
	var receipts []model.Event
	for _, one := range settled {
		receipt := attempts.owner
		receipt.Type, receipt.Actor, receipt.Payload = attempts.receiptType, graphWriter, one.payload
		appended, err := deps.Broker.Append(ctx, tx, receipt)
		if err != nil {
			return nil, false, fmt.Errorf("append the %s receipt of %s %s's attempt %d: %w", attempts.receiptType, post.Kind, post.ID, one.attempt, err)
		}
		receipts = append(receipts, appended)
	}
	slog.Info("dispatch outbox: a copy the listener kept of a delivery for a role ended with no session taking it; its unanswered attempts are settled undelivered",
		"kind", post.Kind, "post", post.ID, "role", notice.Role, "envelope_id", notice.EventID,
		"copy_sequence", notice.Sequence, "forward_unconfirmed", notice.ForwardUnconfirmed, "settled", len(receipts))
	return receipts, true, nil
}

func noticedCopy(ctx context.Context, reader KeptLaneReader, stored bus.StoredMessage, notice bus.KeptCopyExpiry) (string, error) {
	if notice.Sequence == 0 || notice.Sequence >= stored.Sequence {
		return fmt.Sprintf("it names the copy at sequence %d, which is not below its own %d", notice.Sequence, stored.Sequence), nil
	}
	held, err := laneCopyAt(ctx, reader, notice.Role, notice.Sequence, notice.CopyKind(), notice.SourceEventID, notice.DedupeKey)
	if err != nil {
		return "", err
	}
	switch held.state {
	case laneCopyOfEvent:
		if held.item.EventID != notice.EventID {
			return fmt.Sprintf("role %s's kept lane holds at sequence %d event %s's copy under dedupe key %s as envelope %q, not the notice's envelope %q",
				notice.Role, notice.Sequence, notice.SourceEventID, notice.DedupeKey, held.item.EventID, notice.EventID), nil
		}
		return "", nil
	case laneCopyUndecodable:
		return fmt.Sprintf("role %s's kept lane holds at sequence %d a message no read can decode, which is no copy Dispatch's outbox kept: %v",
			notice.Role, notice.Sequence, held.decodeErr), nil
	case laneCopyOther:
		return fmt.Sprintf("role %s's kept lane holds at sequence %d another copy than event %s's under dedupe key %s (event %q, source %q, dedupe key %q)",
			notice.Role, notice.Sequence, notice.SourceEventID, notice.DedupeKey, held.item.SourceEventID, held.item.Source, held.item.DedupeKey), nil
	}
	first, err := reader.NextStoredMessage(ctx, ">", 1)
	switch {
	case errors.Is(err, natsgo.ErrMsgNotFound):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("read the first message the stream holds: %w", err)
	case notice.Sequence < first.Sequence:
		return "", nil
	}
	return fmt.Sprintf("role %s's kept lane holds nothing at sequence %d, which is at or past the first message the stream holds (%d), so no copy of the lane's was dropped there",
		notice.Role, notice.Sequence, first.Sequence), nil
}

type laneCopyState int

const (
	laneCopyNone laneCopyState = iota
	laneCopyUndecodable
	laneCopyOther
	laneCopyOfEvent
)

type laneCopy struct {
	state     laneCopyState
	item      contracts.Envelope
	decodeErr error
}

func laneCopyAt(ctx context.Context, reader KeptLaneReader, role string, seq uint64, want bus.KeptCopyKind, sourceEventID, dedupeKey string) (laneCopy, error) {
	stored, err := reader.NextStoredMessage(ctx, bus.KeptRoleSubject(role), seq)
	if errors.Is(err, natsgo.ErrMsgNotFound) || err == nil && stored.Sequence != seq {
		return laneCopy{state: laneCopyNone}, nil
	}
	if err != nil {
		return laneCopy{}, fmt.Errorf("read role %s's kept lane at %d: %w", role, seq, err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		return laneCopy{state: laneCopyUndecodable, decodeErr: err}, nil
	}
	if !copyOfEvent(item, want, sourceEventID, dedupeKey) {
		return laneCopy{state: laneCopyOther, item: item}, nil
	}
	return laneCopy{state: laneCopyOfEvent, item: item}, nil
}

func copyOfEvent(item contracts.Envelope, want bus.KeptCopyKind, sourceEventID, dedupeKey string) bool {
	return bus.ClassifyKeptCopy(item) == want && item.SourceEventID == sourceEventID && item.DedupeKey == dedupeKey
}

func routedToRole(ctx context.Context, tx pgx.Tx, eventID int64, role string) (bool, error) {
	var routed bool
	err := tx.QueryRow(ctx, `
		select exists (select 1 from events where id = $1 and $2 = any(published_destinations))
		    or exists (select 1 from comment_fallback_copies where event_id = $1 and destination = $2)
	`, eventID, contracts.RoleTopicPrefix+role).Scan(&routed)
	return routed, err
}

func recordExpiry(ctx context.Context, deps Deps, tx pgx.Tx, eventID int64, notice bus.KeptCopyExpiry) (*model.Event, error) {
	keptAt, droppedAt := time.UnixMilli(notice.KeptAt).UTC(), time.UnixMilli(notice.DroppedAt).UTC()
	attempts := slog.Group("expiry", "event_id", eventID, "role", notice.Role, "notice_attempt", notice.Attempt,
		"copy_sequence", notice.Sequence, "dedupe_key", notice.DedupeKey)
	var repeat, ended bool
	var attempt int
	if err := tx.QueryRow(ctx, `
		select coalesce(bool_or(copy_sequence = $3), false), coalesce(bool_or(outcome = $4), false),
		       coalesce(max(keep_attempt), 0) + 1
		from outbox_role_copy_expiries where event_id = $1 and role = $2
	`, eventID, notice.Role, int64(notice.Sequence), expiryUndelivered).Scan(&repeat, &ended, &attempt); err != nil {
		return nil, err
	}
	if repeat {
		slog.Info("dispatch outbox: an expiry notice repeats one already recorded", attempts)
		return nil, nil
	}
	if ended {
		slog.Info("dispatch outbox: an expiry notice names an event already recorded undelivered to the role; nothing is kept again", attempts)
		return nil, nil
	}
	undelivered := attempt >= maxRoleKeeps
	tag, err := tx.Exec(ctx, `
		insert into outbox_role_copy_expiries
			(event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
		values ($1, $2, $3, $4, $5, $6, $7, case when $8 then now() end, case when $8 then $9 end)
		on conflict (event_id, role, keep_attempt) do nothing
	`, eventID, notice.Role, attempt, int64(notice.Sequence), notice.DedupeKey, keptAt, droppedAt, undelivered, expiryUndelivered)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, nil
	}
	if !undelivered {
		slog.Info("dispatch outbox: a kept copy's hour ended with no session taking it; the event is kept again",
			attempts, "keeps", attempt, "next_attempt", attempt+1)
		return nil, nil
	}
	return endRoleDelivery(ctx, deps, tx, model.RoleUndeliveredEventPayload{
		EventID: eventID, Role: notice.Role, Keeps: attempt, KeptAt: keptAt, DroppedAt: droppedAt, Reason: model.RoleUndeliveredExpired,
	})
}
