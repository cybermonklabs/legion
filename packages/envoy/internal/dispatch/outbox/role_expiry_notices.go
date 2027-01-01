package outbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/roleholder"
)

var (
	keptExpiryNotices = bus.KeptExpiredSubject(">")
	keptMessages      = bus.KeptFilter()
)

// shortName is name as a log line carries it: whole, or its start where it is too long to read.
func shortName(name string) string {
	const most = 300
	if len(name) <= most {
		return name
	}
	return name[:most] + "…"
}

func (o *Outbox) readKeptExpiries(ctx context.Context, hold fence) (full, failed bool) {
	return o.readKeptNotices(ctx, hold, keptNoticeRead{
		cursorTable:  keptExpiryCursor,
		subjects:     keptExpiryNotices,
		record:       recordKeptExpiry,
		readFailed:   "dispatch outbox: read the expiry notices",
		notTheHolder: "dispatch outbox: the publisher hold is no longer this process's, so the expiry notices are left to the hold's next pass",
		recordFailed: "dispatch outbox: record an expiry notice",
	})
}

type keptNoticeRead struct {
	cursorTable, subjects                  string
	record                                 func(ctx context.Context, deps Deps, instance uuid.UUID, stored bus.StoredMessage, streamID string) error
	readFailed, notTheHolder, recordFailed string
}

func (o *Outbox) readKeptNotices(ctx context.Context, hold fence, read keptNoticeRead) (full, failed bool) {
	deps, instance, stream := o.deps, o.instance, &o.keptStream
	if deps.KeptLanes == nil || ctx.Err() != nil || o.pastDeadline(hold) {
		return false, false
	}
	after, proceed, failed := keptNoticeStart(ctx, deps, instance, stream, read.cursorTable)
	if !proceed {
		return false, failed
	}
	for range batchSize {
		searchedBefore := stream.searched[read.subjects]
		stored, searched, err := deps.KeptLanes.NextKeptMessage(ctx, read.subjects, after, searchedBefore)
		further := searched.Through != searchedBefore.Through
		if stream.searched == nil {
			stream.searched = map[string]bus.KeptSearch{}
		}
		stream.searched[read.subjects] = searched
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return false, false
		}
		if err != nil {
			if further && ctx.Err() == nil && !errors.Is(err, bus.ErrUnreadableSubject) {
				return true, false
			}
			if !lostToContextEnd(ctx, err) {
				slog.Error(read.readFailed, "after", after, "error", err)
			}
			return false, true
		}
		if err := read.record(ctx, deps, instance, stored, stream.id); err != nil {
			if errors.Is(err, errNotTheHolder) {
				slog.Warn(read.notTheHolder, "sequence", stored.Sequence)
				return false, false
			}
			if !lostToContextEnd(ctx, err) {
				slog.Error(read.recordFailed, "sequence", stored.Sequence, "error", err)
			}
			return false, true
		}
		after = stored.Sequence
	}
	return true, false
}

const (
	keptExpiryCursor  = "outbox_kept_expiry_cursor"
	keptForwardCursor = "outbox_kept_forward_cursor"
)

func keptNoticeStart(ctx context.Context, deps Deps, instance uuid.UUID, stream *keptStreamRead, cursorTable string) (after uint64, proceed, failed bool) {
	var readCursor, setBack string
	switch cursorTable {
	case keptExpiryCursor:
		readCursor = `select sequence, stream_id from outbox_kept_expiry_cursor`
		setBack = `
			update outbox_kept_expiry_cursor set sequence = 0, stream_id = $3
			where sequence = $1 and stream_id = $2
			  and exists (select 1 from duty_holds where name = $4 and holder = $5 and expires_at > now())
		`
	case keptForwardCursor:
		readCursor = `select sequence, stream_id from outbox_kept_forward_cursor`
		setBack = `
			update outbox_kept_forward_cursor set sequence = 0, stream_id = $3
			where sequence = $1 and stream_id = $2
			  and exists (select 1 from duty_holds where name = $4 and holder = $5 and expires_at > now())
		`
	default:
		panic("dispatch outbox: " + cursorTable + " is no notice read's cursor")
	}
	var cursor int64
	var cursorStream string
	err := deps.Store.Pool.QueryRow(ctx, readCursor).Scan(&cursor, &cursorStream)
	written := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: read a kept-lane notices' cursor", "cursor", cursorTable, "error", err)
		}
		return 0, false, true
	}
	if err := stream.refresh(ctx, deps.KeptLanes, written && cursorStream != stream.id); err != nil {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: read the stream's identity for a kept-lane notices' cursor", "cursor", cursorTable, "error", err)
		}
		return 0, false, true
	}
	if !written || cursorStream == stream.id {
		return uint64(cursor), true, false
	}
	tag, err := deps.Store.Pool.Exec(ctx, setBack, cursor, cursorStream, stream.id, publisherHold, instance)
	if err != nil {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: set a kept-lane notices' cursor back to the stream's start", "cursor", cursorTable, "error", err)
		}
		return 0, false, true
	}
	if tag.RowsAffected() == 0 {
		return 0, false, false
	}
	slog.Error("dispatch outbox: a kept-lane notices' cursor counts in a stream created again since; it is set back to this stream's start, and its notices are read from the first it holds",
		"cursor", cursorTable, "sequence", cursor, "cursor_stream_id", cursorStream, "stream_id", stream.id)
	return 0, true, false
}

type keptStreamRead struct {
	id       string
	at       time.Time
	searched map[string]bus.KeptSearch
}

func (r *keptStreamRead) refresh(ctx context.Context, reader KeptLaneReader, force bool) error {
	if !force && !r.at.IsZero() && time.Since(r.at) < keptExpiryReadEvery {
		return nil
	}
	id, err := reader.StreamID(ctx)
	if err != nil {
		return err
	}
	r.id, r.at = id, time.Now()
	return nil
}

// The bounds on the identities that a notice of a kept copy names. A notice that names a longer
// one names no copy, role or session that Dispatch answers for, so the outbox passes it over before
// its transaction (keptIdentityPastItsBound):
//
//   - A role holds at most native.RoleMaxBytes, and a session id at most
//     native.NativeSessionIDMaxBytes, the longer of the two paths' (native.LegacySessionIDMaxBytes).
//   - keptEnvelopeIDMaxBytes is the longest envelope id of a copy that such a notice names: the 32
//     hexadecimal digits of id.New, which contracts.MessageEnvelope gives the envelope of each
//     delivery for a role (rolePostEnvelope in internal/dispatch/api/conversations, and the
//     listener's publish route, publishMessage in cmd/listener), which is more than the 29 bytes at
//     most of events.EnvelopeEventID, the envelope id of an outbox event's copy.
//   - keptDedupeKeyMaxBytes is the longest dedupe key of such a copy: bus.PublishDedupePrefix and
//     the idempotency key of a comment's mention of a role (model.CommentMentionIdempotencyKey),
//     <comment id>:role:<role>:<mode>:<attempt>, for a role of native.RoleMaxBytes, a mode of the
//     longest (steer and aside, 5 bytes) and an attempt of the most digits an int holds (19). The
//     key of a message's delivery, <message id>:<mode> (model.MessageIdempotencyKey), and that of
//     an outbox event's copy, its envelope id, are shorter. This bound is above the 2704 bytes of a
//     btree entry, and may be: no index holds a dedupe key. The settle of a delivery writes none,
//     and outbox_role_copy_expiries, where the expiry of an outbox event's copy records it, holds
//     it in no index (TestNoIndexHoldsAKeptNoticesDedupeKey), so a key within the bound is never
//     refused for its length (SQLSTATE 54000).
//
// TestTheBoundsOnAKeptNoticesIdentitiesAreTheLongestEnvoyMints holds both bounds to those mints.
// The records of a delivery's copy, kept_delivery_expiries and kept_delivery_forwards, hold the
// whole role, and the role's digest only where PostgreSQL refuses the whole role's key
// (RecordKeptDeliveryExpiry and RecordKeptDeliveryForward in internal/dispatch/store), so each
// such record is written for every role within its bound. outbox_role_copy_expiries, the record
// of an outbox event's copy, keys the whole role, which its re-keep publishes to, and PostgreSQL
// refuses that key for a role of random text whose entry is longer than 2704 bytes (SQLSTATE
// 54000). The outbox writes the record of each notice in a savepoint (inKeptNoticeSavepoint), and
// passes over a notice whose record PostgreSQL refuses so: the event is not kept again for that
// role, and no attempt of Dispatch's waits on it.
const (
	keptEnvelopeIDMaxBytes = 32
	keptDedupeKeyMaxBytes  = len(bus.PublishDedupePrefix) + len("00000000-0000-0000-0000-000000000000") +
		len(":role:") + native.RoleMaxBytes + len(":steer") + len(":") + len("9223372036854775807")
)

// keptIdentity is one identity that a notice of a kept copy names, and the most bytes that any of
// its kind that Dispatch answers for holds.
type keptIdentity struct {
	name  string
	text  string
	bound int
}

// keptIdentityPastItsBound is the refusal of a notice that names an identity longer than its
// bound, or nil.
func keptIdentityPastItsBound(identities ...keptIdentity) error {
	for _, identity := range identities {
		if len(identity.text) > identity.bound {
			return fmt.Errorf("its %s is %d bytes, longer than any %s that Dispatch answers for (%d bytes)",
				identity.name, len(identity.text), identity.name, identity.bound)
		}
	}
	return nil
}

// inKeptNoticeSavepoint runs record, the writes of the record of a kept-lane notice on tx, in a
// savepoint that tx.Begin opens. Where PostgreSQL refuses one of them for an index entry longer than
// a btree entry holds (SQLSTATE 54000, program_limit_exceeded), as it refuses the key of
// outbox_role_copy_expiries for a role of random text near native.RoleMaxBytes, the savepoint is
// rolled back and released (store.RollbackAndRelease), which leaves tx open and as it was before
// record, and the refusal is answered: the caller passes the notice over and moves its cursor past
// it, so no notice stops the cursor at its record. record writes on tx itself, not on the savepoint,
// since a write that it queues to the commit (a model.CommitComment) holds tx until then; a
// transaction of a Pool counts a write to the savepoint that is open, so the rollback takes the
// refused writes out of what tx wrote. Any other error of record is answered as err, on which the
// transaction is rolled back and the notice is read again on the next pass.
func inKeptNoticeSavepoint(ctx context.Context, tx pgx.Tx, record func() error) (refused, err error) {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	recordErr := record()
	var pgErr *pgconn.PgError
	switch {
	case recordErr == nil:
		return nil, savepoint.Commit(ctx)
	case !errors.As(recordErr, &pgErr) || pgErr.Code != pgerrcode.ProgramLimitExceeded:
		return nil, recordErr
	}
	if err = store.RollbackAndRelease(ctx, savepoint); err != nil {
		return nil, err
	}
	return fmt.Errorf("PostgreSQL refused its record for an index entry longer than a btree entry holds: %w", recordErr), nil
}

type expiryNotice struct {
	bus.KeptCopyExpiry
	post    listenerwire.DispatchPost
	eventID int64
	refusal error
}

func readExpiryNotice(ctx context.Context, reader KeptLaneReader, stored bus.StoredMessage) (expiryNotice, error) {
	var read expiryNotice
	decodeErr := json.Unmarshal(stored.Data, &read.KeptCopyExpiry)
	notice := read.KeptCopyExpiry
	var kindErr error
	switch notice.CopyKind() {
	case bus.KeptCopyDispatchDelivery:
		read.post, _ = bus.ParseDispatchPostEventID(notice.SourceEventID)
	case bus.KeptCopyOutbox:
		read.eventID, kindErr = strconv.ParseInt(notice.SourceEventID, 10, 64)
	default:
		kindErr = fmt.Errorf("its dedupe key %q, its source event id %q and its keep_for %q name neither an outbox event's copy nor a delivery's", notice.DedupeKey, notice.SourceEventID, notice.KeepFor)
	}
	read.refusal = errors.Join(decodeErr, kindErr)
	pastBound := keptIdentityPastItsBound(
		keptIdentity{"role", notice.Role, native.RoleMaxBytes},
		keptIdentity{"envelope id", notice.EventID, keptEnvelopeIDMaxBytes},
		keptIdentity{"dedupe key", notice.DedupeKey, keptDedupeKeyMaxBytes},
	)
	switch {
	case read.refusal != nil:
	case pastBound != nil:
		read.refusal = pastBound
	case !roles.Valid(notice.Role):
		read.refusal = fmt.Errorf("its role %q is no role name", notice.Role)
	case stored.Subject != bus.KeptExpiredSubject(notice.Role):
		read.refusal = fmt.Errorf("it was stored on %s, not on role %s's expiry subject", stored.Subject, notice.Role)
	case !text.Storable(notice.EventID) || !text.Storable(notice.DedupeKey):
		// PostgreSQL refuses such text (SQLSTATE 22021), so no copy Dispatch recorded has it, and
		// a write of it would stop the cursor at this notice.
		read.refusal = fmt.Errorf("its envelope id %q or its dedupe key %q holds text PostgreSQL does not store, which no copy Dispatch answers for has",
			notice.EventID, notice.DedupeKey)
	default:
		reason, err := noticedCopy(ctx, reader, stored, notice.NoticedCopy)
		if err != nil {
			return expiryNotice{}, err
		}
		if reason != "" {
			read.refusal = errors.New(reason)
		}
	}
	return read, nil
}

func recordKeptExpiry(ctx context.Context, deps Deps, instance uuid.UUID, stored bus.StoredMessage, streamID string) error {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	read, err := readExpiryNotice(ctx, deps.KeptLanes, stored)
	if err != nil {
		return err
	}
	notice, kind, post, eventID := read.KeptCopyExpiry, read.CopyKind(), read.post, read.eventID
	return inHolderTransaction(ctx, deps, instance, fmt.Sprintf("expiry notice %d", stored.Sequence), func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
		var written holderWrite
		refusal := read.refusal
		if refusal == nil {
			refused, err := inKeptNoticeSavepoint(ctx, tx, func() error {
				switch kind {
				case bus.KeptCopyDispatchDelivery:
					var held bool
					var err error
					if written, held, err = settleKeptDelivery(ctx, deps, tx, post, notice); err != nil {
						return err
					}
					if !held {
						refusal = fmt.Errorf("the store holds no delivery of the %s %s to role %s", post.Kind, post.ID, notice.Role)
					}
				case bus.KeptCopyOutbox:
					eventType, routed, err := routedEventToRole(ctx, tx, eventID, notice.Role)
					if err != nil {
						return err
					}
					if !routed {
						refusal = fmt.Errorf("event %d was never routed to role %s", eventID, notice.Role)
					} else if written.commitComment, err = recordExpiry(ctx, deps, tx, eventID, notice, eventType == model.ControllerFeedEventType); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				return holderWrite{}, err
			}
			if refused != nil {
				written, refusal = holderWrite{}, refused
			}
		}
		if refusal != nil {
			slog.Error("dispatch outbox: an expiry notice names no copy this outbox answers for on a role; it is passed over",
				"sequence", stored.Sequence, "subject", shortName(stored.Subject), "event_id", notice.EventID,
				"source_event_id", notice.SourceEventID, "role", shortName(notice.Role), "copy_sequence", notice.Sequence, "error", refusal)
		}
		if err := moveKeptNoticeCursor(ctx, tx, keptExpiryCursor, stored.Sequence, streamID); err != nil {
			return holderWrite{}, err
		}
		return written, nil
	})
}

func moveKeptNoticeCursor(ctx context.Context, tx pgx.Tx, cursorTable string, seq uint64, streamID string) error {
	var move string
	switch cursorTable {
	case keptExpiryCursor:
		move = `
			insert into outbox_kept_expiry_cursor (id, sequence, stream_id) values (true, $1, $2)
			on conflict (id) do update set
				sequence = case when outbox_kept_expiry_cursor.stream_id = excluded.stream_id
					then greatest(outbox_kept_expiry_cursor.sequence, excluded.sequence) else excluded.sequence end,
				stream_id = excluded.stream_id
		`
	case keptForwardCursor:
		move = `
			insert into outbox_kept_forward_cursor (id, sequence, stream_id) values (true, $1, $2)
			on conflict (id) do update set
				sequence = case when outbox_kept_forward_cursor.stream_id = excluded.stream_id
					then greatest(outbox_kept_forward_cursor.sequence, excluded.sequence) else excluded.sequence end,
				stream_id = excluded.stream_id
		`
	default:
		panic("dispatch outbox: " + cursorTable + " is no notice read's cursor")
	}
	_, err := tx.Exec(ctx, move, int64(seq), streamID)
	return err
}

type keptDeliveryAttempts struct {
	laterRelease bool
	owner        model.Event
	// fail ends each attempt that the copy envelopeID carried and that has no reply: one that waits for a holder
	// with the failure of the component that deferred it, unheld.listener or unheld.roleService, and one that was
	// sent to a session with the failure sent.
	fail       func(ctx context.Context, tx pgx.Tx, envelopeID string, unheld keptFailures, sent string) ([]settledAttempt, error)
	deliver    func(ctx context.Context, tx pgx.Tx, envelopeID, session string) ([]settledAttempt, error)
	queuedMode func(ctx context.Context, tx pgx.Tx, envelopeID string) (string, error)
}

type keptFailures struct {
	listener, roleService string
}

type settledAttempt struct {
	attempt   int
	sent      bool
	createdAt time.Time
	failure   string
	receipt   model.Event
}

func keptDeliveryAttemptsOf(ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, target string) (keptDeliveryAttempts, bool, error) {
	if post.Kind == listenerwire.DispatchPostComment {
		return keptCommentAttempts(ctx, tx, post, target)
	}
	return keptMessageAttempts(ctx, tx, post, target)
}

// lostAnswerCauseSQL is the cause that the intent of the attempt in row d keeps of a try that may have
// arrived, one of causes, and null where it keeps none.
func lostAnswerCauseSQL(kind, post, target, causes string) string {
	return `(select i.last_error from delivery_intents i
		where i.post_kind = ` + kind + ` and i.post_id = ` + post + ` and i.target = ` + target + `
		  and i.attempt = d.attempt and i.last_error = any(` + causes + `))`
}

func keptCommentAttempts(ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, target string) (keptDeliveryAttempts, bool, error) {
	var owner model.Event
	var askID *string
	var laterRelease bool
	err := tx.QueryRow(ctx, `
		select issue_key, artifact_id::text, ask_id::text, `+model.LaterReleasePostSQL("comments.id")+` from comments
		where id = $1 and exists (select 1 from comment_deliveries where comment_id = $1 and target = $2)
	`, post.ID, target).Scan(&owner.IssueKey, &owner.ArtifactID, &askID, &laterRelease)
	if errors.Is(err, pgx.ErrNoRows) {
		return keptDeliveryAttempts{}, false, nil
	}
	if err != nil {
		return keptDeliveryAttempts{}, false, err
	}
	return keptDeliveryAttempts{
		laterRelease: laterRelease,
		owner:        owner,
		fail: func(ctx context.Context, tx pgx.Tx, envelopeID string, unheld keptFailures, sent string) ([]settledAttempt, error) {
			rows, err := tx.Query(ctx, `
				update comment_deliveries d set state = 'failed',
					error = coalesce(`+lostAnswerCauseSQL("$6", "d.comment_id", "d.target", "$7")+`,
						case when d.state = 'sent' then $5 when d.deferred_by = '`+model.DeferredByRoleService+`' then $8 else $4 end),
					`+model.KeptExpiryMoveSQL+`
				from comment_deliveries was
				where d.comment_id = $1 and d.target = $2 and d.envelope_id = $3 and d.reply_id is null
				  and (d.state = 'sent' and $5 <> '' or d.state = 'queued' and d.session_id is null)
				  and was.comment_id = d.comment_id and was.target = d.target and was.attempt = d.attempt
				returning d.attempt, d.delivery, d.session_id, d.duplicate, d.error, coalesce(d.deferred_by, ''), was.state = 'sent'
			`, post.ID, target, envelopeID, unheld.listener, sent, model.IntentPostComment, rolesend.PossiblyDeliveredCauses, unheld.roleService)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, func(row pgx.CollectableRow) (settledAttempt, error) {
				payload := model.CommentDeliveryEventPayload{
					CommentID: post.ID, AskID: askID, Target: target, State: model.DeliveryStateFailed,
				}
				var wasSent bool
				err := row.Scan(&payload.Attempt, &payload.Delivery, &payload.SessionID, &payload.Duplicate, &payload.Error, &payload.DeferredBy, &wasSent)
				return settledAttempt{attempt: payload.Attempt, sent: wasSent, failure: payload.Error, receipt: model.CommentDeliveryEvent.New(owner, graphWriter, payload)}, err
			})
		},
		deliver: func(ctx context.Context, tx pgx.Tx, envelopeID, session string) ([]settledAttempt, error) {
			rows, err := tx.Query(ctx, `
				update comment_deliveries
				set state = 'sent', session_id = $4, envelope_id = $3, error = null, kept_expiry_envelope_id = null
				where comment_id = $1 and target = $2 and (session_id is null or state = 'failed') and reply_id is null
				  and `+model.KeptForwardSettlesSQL("$3")+`
				returning attempt, created_at, delivery, duplicate
			`, post.ID, target, envelopeID, session)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, func(row pgx.CollectableRow) (settledAttempt, error) {
				payload := model.CommentDeliveryEventPayload{
					CommentID: post.ID, AskID: askID, Target: target, SessionID: &session, State: model.DeliveryStateSent,
				}
				var settled settledAttempt
				err := row.Scan(&payload.Attempt, &settled.createdAt, &payload.Delivery, &payload.Duplicate)
				settled.attempt, settled.receipt = payload.Attempt, model.CommentDeliveryEvent.New(owner, graphWriter, payload)
				return settled, err
			})
		},
		queuedMode: func(ctx context.Context, tx pgx.Tx, envelopeID string) (string, error) {
			var mode string
			err := tx.QueryRow(ctx, `
				select delivery from comment_deliveries
				where comment_id = $1 and target = $2 and envelope_id = $3 and state = 'queued' and session_id is null and reply_id is null
				order by attempt desc limit 1
			`, post.ID, target, envelopeID).Scan(&mode)
			if errors.Is(err, pgx.ErrNoRows) {
				return "", nil
			}
			return mode, err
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
		owner: owner,
		fail: func(ctx context.Context, tx pgx.Tx, envelopeID string, unheld keptFailures, sent string) ([]settledAttempt, error) {
			rows, err := tx.Query(ctx, `
				update message_deliveries d set state = 'failed',
					error = coalesce(`+lostAnswerCauseSQL("$5", "d.message_id", "$6", "$7")+`,
						case when d.state = 'sent' then $4 when d.deferred_by = '`+model.DeferredByRoleService+`' then $8 else $3 end),
					`+model.KeptExpiryMoveSQL+`
				from message_deliveries was
				where d.message_id = $1 and d.envelope_id = $2 and d.reply_id is null
				  and (d.state = 'sent' and $4 <> '' or d.state = 'queued' and d.session_id = '')
				  and was.message_id = d.message_id and was.attempt = d.attempt
				returning d.attempt, d.delivery, d.session_id, d.duplicate, d.error, coalesce(d.deferred_by, ''), was.state = 'sent'
			`, post.ID, envelopeID, unheld.listener, sent, model.IntentPostMessage, target, rolesend.PossiblyDeliveredCauses, unheld.roleService)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, func(row pgx.CollectableRow) (settledAttempt, error) {
				payload := model.MessageDeliveryEventPayload{
					MessageID: post.ID, Target: target, State: model.DeliveryStateFailed,
				}
				var wasSent bool
				err := row.Scan(&payload.Attempt, &payload.Delivery, &payload.SessionID, &payload.Duplicate, &payload.Error, &payload.DeferredBy, &wasSent)
				return settledAttempt{attempt: payload.Attempt, sent: wasSent, failure: payload.Error, receipt: model.MessageDeliveryEvent.New(owner, graphWriter, payload)}, err
			})
		},
		deliver: func(ctx context.Context, tx pgx.Tx, envelopeID, session string) ([]settledAttempt, error) {
			rows, err := tx.Query(ctx, `
				update message_deliveries
				set state = 'sent', session_id = $3, envelope_id = $2, error = null, kept_expiry_envelope_id = null
				where message_id = $1 and (session_id = '' or state = 'failed') and reply_id is null
				  and `+model.KeptForwardSettlesSQL("$2")+`
				returning attempt, created_at, delivery, duplicate
			`, post.ID, envelopeID, session)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, func(row pgx.CollectableRow) (settledAttempt, error) {
				payload := model.MessageDeliveryEventPayload{
					MessageID: post.ID, Target: target, SessionID: session, State: model.DeliveryStateSent,
				}
				var settled settledAttempt
				err := row.Scan(&payload.Attempt, &settled.createdAt, &payload.Delivery, &payload.Duplicate)
				settled.attempt, settled.receipt = payload.Attempt, model.MessageDeliveryEvent.New(owner, graphWriter, payload)
				return settled, err
			})
		},
		queuedMode: func(ctx context.Context, tx pgx.Tx, envelopeID string) (string, error) {
			var mode string
			err := tx.QueryRow(ctx, `
				select delivery from message_deliveries
				where message_id = $1 and envelope_id = $2 and state = 'queued' and session_id = '' and reply_id is null
				order by attempt desc limit 1
			`, post.ID, envelopeID).Scan(&mode)
			if errors.Is(err, pgx.ErrNoRows) {
				return "", nil
			}
			return mode, err
		},
	}, true, nil
}

func settleKeptDelivery(ctx context.Context, deps Deps, tx pgx.Tx, post listenerwire.DispatchPost, notice bus.KeptCopyExpiry) (written holderWrite, held bool, err error) {
	attempts, held, err := keptDeliveryAttemptsOf(ctx, tx, post, "role:"+notice.Role)
	if err != nil || !held {
		return holderWrite{}, false, err
	}
	end := keptDeliveryEndOf(notice)
	if attempts.laterRelease {
		if end, err = recordKeptDeliveryEnd(ctx, tx, post, notice, end); err != nil {
			return holderWrite{}, false, err
		}
		slog.Info("dispatch outbox: a kept copy of a delivery for a role ended undelivered; the later release wrote the post, so its end is recorded and its attempts are left to that release",
			"kind", post.Kind, "post", post.ID, "role", notice.Role, "envelope_id", notice.EventID,
			"copy_sequence", notice.Sequence, "cause", end.Cause, "forward_unconfirmed", end.ForwardUnconfirmed)
		return holderWrite{}, true, nil
	}
	if err := deps.Broker.LockOwners(ctx, tx, attempts.owner); err != nil {
		return holderWrite{}, false, err
	}
	// The settle is worded by the end the row holds after the record, not by the notice: a repeated
	// notice of the copy changes no cause, mode or keep time the row holds, and the API's settle of
	// an attempt whose send reports later words it by that row too (keptDeliveryEnded in
	// internal/dispatch/api), so both errors match.
	if end, err = recordKeptDeliveryEnd(ctx, tx, post, notice, end); err != nil {
		return holderWrite{}, false, err
	}
	mode := end.Mode
	if end.Cause == listenerwire.KeptExpiryCauseDeliveryMode && mode == "" {
		if mode, err = attempts.queuedMode(ctx, tx, notice.EventID); err != nil {
			return holderWrite{}, false, fmt.Errorf("read the delivery mode of %s %s's attempts to role %s: %w", post.Kind, post.ID, notice.Role, err)
		}
	}
	copied := store.KeptDeliveryCopy{EnvelopeID: notice.EventID, Role: notice.Role, PostKind: post.Kind, PostID: post.ID}
	_, forwarded, err := store.ReadKeptDeliveryForward(ctx, tx, copied)
	if err != nil {
		return holderWrite{}, false, fmt.Errorf("read the forward of the copy %s of %s %s's delivery to role %s: %w", notice.EventID, post.Kind, post.ID, notice.Role, err)
	}
	keptFor, _ := bus.ParseKeepFor(end.KeepFor)
	unheld := rolesend.KeptEnd{Role: notice.Role, KeptFor: keptFor, ForwardUnconfirmed: end.ForwardUnconfirmed, Cause: end.Cause, Mode: mode}
	atService := unheld
	atService.By = model.DeferredByRoleService
	sent := rolesend.KeptEnd{Sent: true, ForwardUnconfirmed: end.ForwardUnconfirmed}
	sentFailure := sent.Failure()
	if forwarded {
		sentFailure = ""
	}
	settled, err := attempts.fail(ctx, tx, notice.EventID, keptFailures{listener: unheld.Failure(), roleService: atService.Failure()}, sentFailure)
	if err != nil {
		return holderWrite{}, false, err
	}
	ended, told, kept := rolesend.End{Role: notice.Role, Post: post}, unheld, ""
	for _, one := range settled {
		if one.sent {
			told = sent
		}
		kept = cmp.Or(kept, rolesend.LastingCause(one.failure))
		appended, err := deps.Broker.Append(ctx, tx, one.receipt)
		if err != nil {
			return holderWrite{}, false, fmt.Errorf("append the %s receipt of %s %s's attempt %d: %w", one.receipt.Type, post.Kind, post.ID, one.attempt, err)
		}
		written.appended = append(written.appended, appended)
		ended.Attempts = append(ended.Attempts, one.attempt)
	}
	if len(settled) != 0 {
		ended.Known = told.Tell(kept)
		if written.commitComment, err = deps.Undelivered.Queue(ctx, tx, ended); err != nil {
			return holderWrite{}, false, err
		}
	}
	slog.Info("dispatch outbox: a kept copy of a delivery for a role ended undelivered; its attempts without a reply are settled undelivered",
		"kind", post.Kind, "post", post.ID, "role", notice.Role, "envelope_id", notice.EventID,
		"copy_sequence", notice.Sequence, "cause", end.Cause, "forward_unconfirmed", end.ForwardUnconfirmed, "settled", len(settled))
	return written, true, nil
}

// keptDeliveryEndOf is the end of a copy that notice says, in the one form a kept_delivery_expiries
// row holds (store.KeptDeliveryEnd). Each value is text PostgreSQL stores, so no notice stops the
// expiry cursor at its record, and two notices that Dispatch reads alike are recorded alike:
//
//   - The keep time is the duration the notice names, as time.Duration.String gives it; 1h0m0s,
//     the listener's default window (roleholder.KeptRoleWindow), where the notice holds no keep_for
//     (bus.KeptCopyExpiry.NamesKeepFor); and store.KeptDeliveryUnknown where bus.ParseKeepFor does
//     not read the keep_for it holds, also an empty one, null, or one that is no string.
//   - The cause is the one the notice names where it is one the listener sends (listenerwire's
//     KeptExpiryCause values); recipient_refused (listenerwire.ReasonRecipientRefused) where it
//     names none and its final_reason, which Envoy's role service writes, is recipient_refused; ""
//     where it names neither, which store.RecordKeptDeliveryExpiry records as expired; and
//     store.KeptDeliveryUnknown otherwise, which model.KeptDeliveryFailure and
//     rolesend.TellKeptEnd word as the end of the copy's keep time, as they word any cause they do
//     not know.
//   - The mode is the one the notice names where PostgreSQL stores it, and "" otherwise. The error
//     of a delivery_mode cause then names the attempt's own delivery mode, as for a notice that
//     names no mode.
func keptDeliveryEndOf(notice bus.KeptCopyExpiry) store.KeptDeliveryEnd {
	end := store.KeptDeliveryEnd{ForwardUnconfirmed: notice.ForwardUnconfirmed, Cause: notice.Cause, Mode: notice.Mode, KeepFor: store.KeptDeliveryUnknown}
	if keptFor, read := bus.ParseKeepFor(notice.KeepFor); read {
		end.KeepFor = keptFor.String()
	} else if !notice.NamesKeepFor() {
		end.KeepFor = roleholder.KeptRoleWindow.String()
	}
	switch notice.Cause {
	case "":
		if notice.FinalReason == listenerwire.ReasonRecipientRefused {
			end.Cause = listenerwire.ReasonRecipientRefused
		}
	case listenerwire.KeptExpiryCauseExpired, listenerwire.KeptExpiryCauseDeliveryMode,
		listenerwire.KeptExpiryCauseKeyConflict, listenerwire.KeptExpiryCauseTooLarge:
	default:
		end.Cause = store.KeptDeliveryUnknown
	}
	if !text.Storable(notice.Mode) {
		end.Mode = ""
	}
	return end
}

// recordKeptDeliveryEnd records end as the end of the copy notice names, and answers the end the
// row holds after the write (store.RecordKeptDeliveryExpiry).
func recordKeptDeliveryEnd(ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, notice bus.KeptCopyExpiry, end store.KeptDeliveryEnd) (store.KeptDeliveryEnd, error) {
	copied := store.KeptDeliveryCopy{EnvelopeID: notice.EventID, Role: notice.Role, PostKind: post.Kind, PostID: post.ID}
	stored, err := store.RecordKeptDeliveryExpiry(ctx, tx, copied, end)
	if err != nil {
		return store.KeptDeliveryEnd{}, fmt.Errorf("record the end of the copy %s of %s %s's delivery to role %s: %w", notice.EventID, post.Kind, post.ID, notice.Role, err)
	}
	return stored, nil
}

func noticedCopy(ctx context.Context, reader KeptLaneReader, stored bus.StoredMessage, named bus.NoticedCopy) (string, error) {
	if named.Sequence == 0 || named.Sequence >= stored.Sequence {
		return fmt.Sprintf("it names the copy at sequence %d, which is not below its own %d", named.Sequence, stored.Sequence), nil
	}
	held, err := laneCopyAt(ctx, reader, named.Role, named.Sequence, named.CopyKind(), named.SourceEventID, named.DedupeKey)
	if err != nil && !errors.Is(err, bus.ErrUnreadableSubject) {
		return "", err
	}
	switch held.state {
	case laneCopyOfEvent:
		if held.item.EventID != named.EventID {
			return fmt.Sprintf("role %s's kept lane holds at sequence %d event %s's copy under dedupe key %s as envelope %q, not the notice's envelope %q",
				named.Role, named.Sequence, named.SourceEventID, named.DedupeKey, held.item.EventID, named.EventID), nil
		}
		return "", nil
	case laneCopyUndecodable:
		return fmt.Sprintf("role %s's kept lane holds at sequence %d a message no read can decode, which is no copy Dispatch answers for: %v",
			named.Role, named.Sequence, held.decodeErr), nil
	case laneCopyOther:
		return fmt.Sprintf("role %s's kept lane holds at sequence %d another copy than event %s's under dedupe key %s (event %q, source %q, dedupe key %q)",
			named.Role, named.Sequence, named.SourceEventID, named.DedupeKey, held.item.SourceEventID, held.item.Source, held.item.DedupeKey), nil
	case laneCopyElsewhere:
		return fmt.Sprintf("the stream holds at sequence %d a message on %s, which is no kept lane of role %s", named.Sequence, held.subject, named.Role), nil
	}
	first, firstErr := reader.NextStoredMessage(ctx, ">", 1)
	switch {
	case firstErr != nil && !errors.Is(firstErr, natsgo.ErrMsgNotFound):
		return "", fmt.Errorf("read the first message the server can read: %w", firstErr)
	case firstErr != nil || named.Sequence < first.Sequence:
		return "", nil
	case err != nil:
		return "", err
	}
	return fmt.Sprintf("role %s's kept lane holds nothing at sequence %d, which is at or past the first message the server can read (%d), so no copy of the lane's ended there",
		named.Role, named.Sequence, first.Sequence), nil
}

type laneCopyState int

const (
	laneCopyNone laneCopyState = iota
	laneCopyElsewhere
	laneCopyUndecodable
	laneCopyOther
	laneCopyOfEvent
)

type laneCopy struct {
	state     laneCopyState
	item      contracts.Envelope
	decodeErr error
	subject   string
}

func laneCopyAt(ctx context.Context, reader KeptLaneReader, role string, seq uint64, want bus.KeptCopyKind, sourceEventID, dedupeKey string) (laneCopy, error) {
	stored, err := reader.StoredMessageAt(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, role), keptMessages, seq)
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return laneCopy{state: laneCopyNone}, nil
	}
	if err != nil {
		return laneCopy{}, fmt.Errorf("read role %s's kept copy at %d: %w", role, seq, err)
	}
	if owner, _, kept := bus.ParseKeptRoleSubject(stored.Subject); !kept || owner != role {
		return laneCopy{state: laneCopyElsewhere, subject: stored.Subject}, nil
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		return laneCopy{state: laneCopyUndecodable, decodeErr: err}, nil
	}
	if !copyOfEvent(item, cmp.Or(stored.Keep.Key, item.DedupeKey), want, sourceEventID, dedupeKey) {
		return laneCopy{state: laneCopyOther, item: item}, nil
	}
	return laneCopy{state: laneCopyOfEvent, item: item}, nil
}

func copyOfEvent(item contracts.Envelope, key string, want bus.KeptCopyKind, sourceEventID, dedupeKey string) bool {
	return bus.ClassifyKeptCopy(item) == want && item.SourceEventID == sourceEventID && key == dedupeKey
}

func routedEventToRole(ctx context.Context, tx pgx.Tx, eventID int64, role string) (eventType string, routed bool, err error) {
	err = tx.QueryRow(ctx, `
		select type,
			exists (select 1 from unnest(published_destinations) as d(topic) where `+subjectnames.RoleClaimSQL("d.topic")+` = $2)
			or exists (select 1 from comment_fallback_copies f
				where f.comment_id = `+store.CastableUUID("payload ->> 'id'")+`
					and f.event_id = $1 and `+subjectnames.RoleClaimSQL("f.destination")+` = $2)
		from event_delivery where id = $1
	`, eventID, role).Scan(&eventType, &routed)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return
}

func recordExpiry(ctx context.Context, deps Deps, tx pgx.Tx, eventID int64, notice bus.KeptCopyExpiry, controllerFeed bool) (model.CommitComment, error) {
	keptAt, droppedAt := time.UnixMilli(notice.KeptAt).UTC(), time.UnixMilli(notice.DroppedAt).UTC()
	attempts := slog.Group("expiry", "event_id", eventID, "role", notice.Role, "notice_attempt", notice.Attempt,
		"copy_sequence", notice.Sequence, "dedupe_key", notice.DedupeKey)
	var repeat, ended, over bool
	var attempt int
	if err := tx.QueryRow(ctx, `
		select coalesce(bool_or(copy_sequence = $3), false), coalesce(bool_or(outcome = $4), false),
		       coalesce(bool_or(outcome = any($5) and dedupe_key = $6), false), coalesce(max(keep_attempt), 0) + 1
		from outbox_role_copy_expiries where event_id = $1 and role = $2
	`, eventID, notice.Role, int64(notice.Sequence), expiryUndelivered, []string{expiryForwarded, expirySkipped}, notice.DedupeKey).
		Scan(&repeat, &ended, &over, &attempt); err != nil {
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
	// A keep whose answer was lost stays in the stream after its retry forwarded or skipped the event. A
	// takeover's copy has a dedupe key of its own, and is owed a keep.
	if over {
		slog.Info("dispatch outbox: an expiry notice names a copy of an event the role is owed no more: it was forwarded to the holder or skipped; nothing is kept again", attempts)
		return nil, nil
	}
	undelivered := !controllerFeed && attempt >= maxRoleKeeps
	tag, err := tx.Exec(ctx, `
		insert into outbox_role_copy_expiries
			(event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome,
			 first_tried_at, last_try_reason, first_try_unknown)
		select $1, $2, $3, $4, $5, $6, $7, case when $8 then now() end, case when $8 then $9 end,
			r.first_tried_at, case when $10 or r.last_try_reason = $11 or r.open_try_at is not null or $3 = 1 and coalesce(r.first_try_unknown, true) then $11 end,
			coalesce(r.first_try_unknown, true)
		from `+roleRowSQL+` and $3 = 1
		on conflict (event_id, role, keep_attempt) do nothing
	`, eventID, notice.Role, attempt, int64(notice.Sequence), notice.DedupeKey, keptAt, droppedAt, undelivered, expiryUndelivered,
		notice.ForwardUnconfirmed, rolesend.MaybeStored)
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
	return endRoleDelivery(ctx, deps, tx, undeliveredCopy{eventID: eventID, role: notice.Role, keeps: attempt, tell: endedAfterEveryKeep})
}
