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
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/roleholder"
	"github.com/sjawhar/envoy/roleresolution"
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
	keptForwardCursor = "outbox_kept_expiry_cursor.forward_sequence"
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
		readCursor = `
			select forward_sequence, forward_stream_id from outbox_kept_expiry_cursor
			where forward_sequence is not null and forward_stream_id is not null
		`
		setBack = `
			update outbox_kept_expiry_cursor set forward_sequence = 0, forward_stream_id = $3
			where forward_sequence = $1 and forward_stream_id = $2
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

const (
	keptEnvelopeIDMaxBytes = 32
	keptDedupeKeyMaxBytes  = len(bus.PublishDedupePrefix) + len("00000000-0000-0000-0000-000000000000") +
		len(":role:") + native.RoleMaxBytes + len(":steer") + len(":") + len("9223372036854775807")
)

type keptIdentity struct {
	name  string
	text  string
	bound int
}

func keptIdentityPastItsBound(identities ...keptIdentity) error {
	for _, identity := range identities {
		if len(identity.text) > identity.bound {
			return fmt.Errorf("its %s is %d bytes, longer than any %s that Dispatch answers for (%d bytes)",
				identity.name, len(identity.text), identity.name, identity.bound)
		}
	}
	return nil
}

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
	case !roleresolution.Valid(notice.Role):
		read.refusal = fmt.Errorf("its role %q is no role name", notice.Role)
	case stored.Subject != bus.KeptExpiredSubject(notice.Role):
		read.refusal = fmt.Errorf("it was stored on %s, not on role %s's expiry subject", stored.Subject, notice.Role)
	case !text.Storable(notice.EventID) || !text.Storable(notice.DedupeKey):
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
			insert into outbox_kept_expiry_cursor (id, sequence, stream_id, forward_sequence, forward_stream_id) values (true, 0, $2, $1, $2)
			on conflict (id) do update set
				forward_sequence = case when outbox_kept_expiry_cursor.forward_stream_id = excluded.forward_stream_id
					then greatest(outbox_kept_expiry_cursor.forward_sequence, excluded.forward_sequence) else excluded.forward_sequence end,
				forward_stream_id = excluded.forward_stream_id
		`
	default:
		panic("dispatch outbox: " + cursorTable + " is no notice read's cursor")
	}
	_, err := tx.Exec(ctx, move, int64(seq), streamID)
	return err
}

type keptDelivery struct {
	post   listenerwire.DispatchPost
	copied attempts.KeptCopy
	owner  model.Event
	askID  *string
}

func keptDeliveryOf(ctx context.Context, tx pgx.Tx, post listenerwire.DispatchPost, copied attempts.KeptCopy) (delivery keptDelivery, held bool, err error) {
	delivery = keptDelivery{post: post, copied: copied}
	err = tx.QueryRow(ctx, `
		select issue_key, artifact_id::text, ask_id::text from comments
		where id = $1 and exists (select 1 from comment_deliveries where comment_id = $1 and target = 'role:' || $2)
	`, copied.PostID, copied.Role).Scan(&delivery.owner.IssueKey, &delivery.owner.ArtifactID, &delivery.askID)
	if errors.Is(err, pgx.ErrNoRows) {
		return keptDelivery{}, false, nil
	}
	return delivery, err == nil, err
}

func (d keptDelivery) queuedMode(ctx context.Context, tx pgx.Tx) (string, error) {
	var mode string
	err := tx.QueryRow(ctx, `
		select delivery from comment_deliveries
		where comment_id = $1 and target = 'role:' || $2 and envelope_id = $3 and state = 'queued' and session_id is null and reply_id is null
		order by attempt desc limit 1
	`, d.copied.PostID, d.copied.Role, d.copied.EnvelopeID).Scan(&mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return mode, err
}

func (d keptDelivery) receipt(attempt model.CommentDelivery) model.Event {
	payload := model.CommentDeliveryEventPayload{
		CommentID: d.post.ID, AskID: d.askID, Target: attempt.Target, Attempt: attempt.Attempt, Delivery: attempt.Delivery,
		SessionID: attempt.SessionID, State: attempt.State, Duplicate: attempt.Duplicate,
	}
	if attempt.Error != nil {
		payload.Error = *attempt.Error
	}
	if attempt.State == model.DeliveryStateFailed && attempt.DeferredBy != nil {
		payload.DeferredBy = *attempt.DeferredBy
	}
	return model.CommentDeliveryEvent.New(d.owner, graphWriter, payload)
}

func settleKeptDelivery(ctx context.Context, deps Deps, tx pgx.Tx, post listenerwire.DispatchPost, notice bus.KeptCopyExpiry) (written holderWrite, held bool, err error) {
	ended := attempts.KeptCopy{PostID: post.ID, Role: notice.Role, EnvelopeID: notice.EventID}
	delivery, held, err := keptDeliveryOf(ctx, tx, post, ended)
	if err != nil || !held {
		return holderWrite{}, false, err
	}
	if err := deps.Broker.LockOwners(ctx, tx, delivery.owner); err != nil {
		return holderWrite{}, false, err
	}
	record, err := attempts.RecordKeptEnd(ctx, tx, ended, keptCopyEndOf(notice))
	if err != nil {
		return holderWrite{}, false, fmt.Errorf("record the end of the copy %s of %s %s's delivery to role %s: %w", notice.EventID, post.Kind, post.ID, notice.Role, err)
	}
	if record.End == nil {
		return holderWrite{}, false, nil
	}
	settled, written, err := delivery.fail(ctx, deps, tx, record, notice.FinalReason != "")
	if err != nil {
		return holderWrite{}, false, err
	}
	slog.Info("dispatch outbox: a kept copy of a delivery for a role ended undelivered; its attempts without a reply are settled undelivered",
		"kind", post.Kind, "post", post.ID, "role", notice.Role, "envelope_id", notice.EventID,
		"copy_sequence", notice.Sequence, "cause", record.End.Cause, "forward_unconfirmed", record.End.ForwardUnconfirmed, "settled", settled)
	return written, true, nil
}

func (d keptDelivery) fail(
	ctx context.Context, deps Deps, tx pgx.Tx, record attempts.CopyRecord, fromService bool,
) (settled int, written holderWrite, err error) {
	end := *record.End
	if end.Cause == listenerwire.KeptExpiryCauseDeliveryMode && end.Mode == "" {
		if end.Mode, err = d.queuedMode(ctx, tx); err != nil {
			return 0, holderWrite{}, fmt.Errorf("read the delivery mode of %s %s's attempts to role %s: %w", d.post.Kind, d.post.ID, d.copied.Role, err)
		}
	}
	keptFor, _ := bus.ParseKeepFor(end.KeepFor)
	unheld := rolesend.KeptEnd{Role: d.copied.Role, KeptFor: keptFor, ForwardUnconfirmed: end.ForwardUnconfirmed, Cause: end.Cause, Mode: end.Mode}
	atService := unheld
	atService.By = model.DeferredByRoleService
	sent := rolesend.KeptEnd{Sent: true, ForwardUnconfirmed: end.ForwardUnconfirmed}
	with := attempts.CopyFailures{
		ByListener: unheld.Failure(), ByRoleService: atService.Failure(), FromRoleService: fromService, Sent: sent.Failure(),
	}
	if record.Session != "" {
		with.Sent = ""
	}
	failed, err := attempts.FailKeptCopy(ctx, tx, d.copied, with)
	if err != nil || len(failed) == 0 {
		return 0, holderWrite{}, err
	}
	undelivered := rolesend.End{Role: d.copied.Role, Post: d.post}
	told, kept := unheld, ""
	for _, one := range failed {
		if one.Sent {
			told = sent
		}
		kept = cmp.Or(kept, rolesend.LastingCause(*one.Attempt.Error))
		receipt := d.receipt(one.Attempt)
		appended, err := deps.Broker.Append(ctx, tx, receipt)
		if err != nil {
			return 0, holderWrite{}, fmt.Errorf("append the %s receipt of %s %s's attempt %d: %w", receipt.Type, d.post.Kind, d.post.ID, one.Attempt.Attempt, err)
		}
		written.appended = append(written.appended, appended)
		undelivered.Attempts = append(undelivered.Attempts, one.Attempt.Attempt)
	}
	undelivered.Known = told.Tell(kept)
	if written.commitComment, err = deps.Undelivered.Queue(ctx, tx, undelivered); err != nil {
		return 0, holderWrite{}, err
	}
	return len(failed), written, nil
}

func keptCopyEndOf(notice bus.KeptCopyExpiry) attempts.CopyEnd {
	end := attempts.CopyEnd{ForwardUnconfirmed: notice.ForwardUnconfirmed, Cause: notice.Cause, Mode: notice.Mode, KeepFor: attempts.KeptCopyUnknown}
	if keptFor, read := bus.ParseKeepFor(notice.KeepFor); read {
		end.KeepFor = keptFor.String()
	} else if !notice.NamesKeepFor() {
		end.KeepFor = roleholder.KeptRoleWindow.String()
		if notice.FinalReason != "" {
			end.KeepFor = model.RoleServiceKeepFor.String()
		}
	}
	switch notice.Cause {
	case "":
		if notice.FinalReason == listenerwire.ReasonRecipientRefused {
			end.Cause = listenerwire.ReasonRecipientRefused
		}
	case listenerwire.KeptExpiryCauseExpired, listenerwire.KeptExpiryCauseDeliveryMode,
		listenerwire.KeptExpiryCauseKeyConflict, listenerwire.KeptExpiryCauseTooLarge:
	default:
		end.Cause = attempts.KeptCopyUnknown
	}
	if !text.Storable(notice.Mode) {
		end.Mode = ""
	}
	return end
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
