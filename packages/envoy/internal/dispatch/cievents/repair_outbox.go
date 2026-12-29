//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// outboxReplayMargin is the margin outboxReplayWindow keeps below the broker's duplicate window: it
// covers the time a publish takes to reach the broker after the replay judged its row's age, and any
// difference between the rates of PostgreSQL's clock, which stamps stored_at and measures the age,
// and the broker's, which measures the window.
const outboxReplayMargin = time.Hour

// outboxReplayWindow is how long after it was stored a stored answer may still be published: the
// notification stream's duplicate window (contracts.DeliveryDuplicateWindow, 72 hours) less
// outboxReplayMargin, 71 hours. Every publish of a row follows its stored_at, so the broker still
// remembers the message id of any copy it took of a younger row, and keeps a second publish to one
// copy.
const outboxReplayWindow = contracts.DeliveryDuplicateWindow - outboxReplayMargin

// outboxRetryWait is how long the stored answers of a subject whose publish failed wait before a
// replay tries them again; each further failure doubles the wait, up to outboxMostRetryWait.
const (
	outboxRetryWait     = 5 * time.Minute
	outboxMostRetryWait = time.Hour
)

// outboxFailuresInARow is how many subjects' publishes in a row may fail before a replay publishes
// no more stored answers, as when the broker refuses every publish: the rest wait for the next pass,
// and the pass keeps its time for its reads.
const outboxFailuresInARow = 3

// outboxPublishesPerPass is the most stored answers one replay publishes, and the most it drops.
const outboxPublishesPerPass = 1000

// outboxWriteTimeout bounds each transaction of the outbox, a lock wait on the key row included.
const outboxWriteTimeout = 10 * time.Second

// outboxEffect is what a stored answer does to the claim of its read: outboxKeep, a covering answer,
// and a terminal one (terminalAnswer's reasons) hold the claim for CIRepairStoredAnswerLease from
// the store; outboxNone leaves the claim's lease as it is. After its publish a terminal answer ends
// reads of its receipt's status version and releases the claim (publishStored).
type outboxEffect string

const (
	outboxNone outboxEffect = "none"
	outboxKeep outboxEffect = "keep"
)

// storedAnswer is a row of ci_repair_outbox: the message, the claim of its read (key, gen), the
// receipt it answers (debt: its object and status version), the answer's boundary and its effect.
type storedAnswer struct {
	id, subject   string
	answer        []byte
	key           repairKey
	debt          receiptDebt
	gen, boundary int64
	effect        string
	notifications int64
	storedAt      time.Time
}

const storedAnswerColumns = `message_id, subject, answer, raw_stream, stream_epoch, repo, head_sha, head_key, kind,
	object_id, context, attempt, claim_gen, boundary, status_at, status_id, effect, notification_epoch, stored_at`

func (r *storedAnswer) targets() []any {
	return []any{&r.id, &r.subject, &r.answer, &r.key.stream, &r.key.epoch, &r.debt.object.Repo, &r.debt.object.HeadSHA,
		&r.key.head, &r.key.kind, &r.key.id, &r.key.context, &r.key.attempt, &r.gen, &r.boundary, &r.debt.statusCreated,
		&r.debt.statusID, &r.effect, &r.notifications, &r.storedAt}
}

// selectStoredAnswers answers the rows of ci_repair_outbox that hold where, with args.
func (s *RepairStep) selectStoredAnswers(ctx context.Context, where string, args ...any) ([]storedAnswer, error) {
	rows, err := collect(ctx, s.Pool, `select `+storedAnswerColumns+` from ci_repair_outbox where `+where,
		(*storedAnswer).targets, args...)
	for i := range rows {
		r := &rows[i]
		r.key.repo = strings.ToLower(r.debt.object.Repo)
		r.debt.epoch = r.key.epoch
		r.debt.object.Kind, r.debt.object.ID, r.debt.object.Name = r.key.kind, r.key.id, r.key.context
		r.debt.object.Attempt = int(r.key.attempt)
	}
	return rows, err
}

// publishableAnswer holds of the pending rows a replay may publish: of the copy stream incarnation
// the replay read ($1, $2), stored less than outboxReplayWindow before ($3, in microseconds), and
// stored by a pass that began in the notification stream's current incarnation ($4): any copy the
// broker took of such a row is in the current incarnation, which remembers its message id.
const publishableAnswer = `raw_stream = $1 and stream_epoch = $2
	and stored_at > now() - $3::bigint * interval '1 microsecond' and notification_epoch = $4`

type notificationEpochKey struct{}

// withNotificationEpoch hands the stores of a pass (storeAnswers) the notification stream's
// incarnation the pass read at its start (publishOutbox).
func withNotificationEpoch(ctx context.Context, epoch int64) context.Context {
	return context.WithValue(ctx, notificationEpochKey{}, epoch)
}

// notificationEpoch answers the notification stream's incarnation the pass read at its start, so a
// store needs no NATS call, or, where the pass read none, reads it.
func (s *RepairStep) notificationEpoch(ctx context.Context) (int64, error) {
	if epoch, ok := ctx.Value(notificationEpochKey{}).(int64); ok {
		return epoch, nil
	}
	info, err := s.Publisher.Bus.NotificationStreamInfo(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the incarnation of the notification stream: %w", err)
	}
	return info.Epoch, nil
}

// lostConnection reports whether err is a NATS call's that lost its connection, which a pass under
// the delivery-reconcile lease (bus.WithLockHeld) gets at once while the connection is down.
func lostConnection(err error) bool {
	return errors.Is(err, bus.ErrRequestLostWithConnection)
}

// storeAnswers stores inputs, the messages that publish the answer of d's read under the claim of
// generation gen through boundary, in ci_repair_outbox with effect, and answers the stored rows. In
// the same transaction it first locks the claim's key row (lockRepairKeys, the first lock of every
// writer of the key), and, for an effect other than outboxNone, holds the claim for
// CIRepairStoredAnswerLease from the time the answer was first stored: answer_stored_at keeps that
// time, so a repeated store of the same answer, which stores no second row, does not move the claim's
// end. Only the claim of generation gen, live, is held. From the commit the answer is published by
// this read or, if this process stops first, by a later pass (publishOutbox).
func (s *RepairStep) storeAnswers(ctx context.Context, d receiptDebt, gen, boundary int64, subject string,
	inputs []contracts.RepairInput, effect outboxEffect) ([]storedAnswer, error) {
	o, k := d.object, claimKey(s.Publisher.CopyStream(), d)
	rows := make([]storedAnswer, len(inputs))
	ids := make([]string, len(inputs))
	answers := make([][]byte, len(inputs))
	for i, in := range inputs {
		answer, err := json.Marshal(in)
		if err != nil {
			return nil, fmt.Errorf("store the answer of %s %d of %s: %w", o.Kind, o.ID, o.Repo, err)
		}
		ids[i], answers[i] = contracts.RepairMessageID(in), answer
		rows[i] = storedAnswer{id: ids[i], subject: subject, answer: answer, key: k, debt: d, gen: gen, boundary: boundary,
			effect: string(effect)}
	}
	notifications, err := s.notificationEpoch(ctx)
	if err != nil {
		return nil, err
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), outboxWriteTimeout)
	defer cancel()
	err = pgx.BeginFunc(write, s.Pool, func(tx pgx.Tx) error {
		if err := lockRepairKeys(write, tx, []repairKey{k}); err != nil {
			return err
		}
		for i := range rows {
			if _, err := tx.Exec(write, `insert into ci_repair_outbox (message_id, subject, answer, raw_stream, stream_epoch,
					repo, head_sha, head_key, kind, object_id, context, attempt, claim_gen, boundary, status_at, status_id, effect,
					notification_epoch)
				values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)
				on conflict (message_id) do nothing`,
				ids[i], subject, answers[i], k.stream, k.epoch, o.Repo, o.HeadSHA, k.head, k.kind, k.id, k.context, k.attempt,
				gen, boundary, d.statusCreated, d.statusID, string(effect), notifications); err != nil {
				return err
			}
		}
		if effect == outboxNone || len(ids) == 0 {
			return nil
		}
		var first time.Time
		if err := tx.QueryRow(write, `select min(stored_at) from ci_repair_outbox where message_id = any($1)`, ids).
			Scan(&first); err != nil {
			return err
		}
		_, err := tx.Exec(write, `update ci_receipt_repairs
			set answer_stored_at = coalesce(answer_stored_at, $10::timestamptz),
				claim_until = coalesce(answer_stored_at, $10::timestamptz) + $11::bigint * interval '1 microsecond',
				updated_at = clock_timestamp()
			where (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key) = ($1, $2, $3, $4, $5, $6, $7, $8)
				and claim_gen = $9 and claim_through > 0 and claim_until > clock_timestamp()`,
			k.stream, k.epoch, k.repo, k.kind, k.id, k.context, k.attempt, k.head, gen, first,
			CIRepairStoredAnswerLease.Microseconds())
		return err
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// publishStored publishes the stored answers rows, whose messages are inputs, on their subject, and
// once the broker has stored every one runs what each publish does to the claim of its row's
// generation, then deletes the rows. A terminal answer ends reads of its receipt's status version
// through the answer's boundary (endReceipt) and then releases the claim; so does an answer GitHub
// gave with 200 that the hub stored without its body, as too_large. It answers whether the hub stored
// an answer without its body. A publish that fails, or a claim write that fails, leaves the rows
// stored, and a later replay publishes them again under the same message ids.
func (s *RepairStep) publishStored(ctx context.Context, rows []storedAnswer, inputs []contracts.RepairInput) (bool, error) {
	if len(rows) == 0 {
		return false, nil
	}
	subject := rows[0].subject
	if s.publishRefused != nil {
		if err := s.publishRefused(subject); err != nil {
			return false, err
		}
	}
	bodiless, err := s.Publisher.PublishInputsBodiless(ctx, subject, inputs)
	if err != nil {
		return false, err
	}
	if s.stopAfterStore != nil && s.stopAfterStore() {
		return false, nil
	}
	var errs error
	stripped := false
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.id
		end := ""
		switch {
		case r.effect != string(outboxNone) && r.effect != string(outboxKeep):
			end = r.effect
		case i < len(bodiless) && bodiless[i] && inputs[i].Status == http.StatusOK && inputs[i].Phase != contracts.RepairPhaseToken:
			end, stripped = "too_large", true
		}
		if end == "" {
			continue
		}
		if err := s.endReceipt(ctx, r.debt, r.boundary, end); err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		errs = errors.Join(errs, s.releaseKey(ctx, r.key, r.gen))
	}
	if errs != nil {
		return stripped, errs
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), outboxWriteTimeout)
	defer cancel()
	_, err = s.Pool.Exec(write, `delete from ci_repair_outbox where message_id = any($1)`, ids)
	return stripped, err
}

// publishOutbox reads the notification stream's incarnation, which it answers, so the pass's stores
// record it, and then publishes, at most outboxPublishesPerPass of them, the pending stored answers
// whose retry wait has passed, those whose publish failed fewest times first and then the oldest,
// each under the message id it was stored with, which the notification stream's duplicate window
// keeps to one copy (publishStored). It publishes only an answer of the copy stream's current
// incarnation stored within outboxReplayWindow by a pass of the notification stream's current
// incarnation (publishableAnswer), and drops the others (dropStoredAnswers). Where a publish fails,
// the pending answers of its subject whose retry wait has passed wait again (deferStoredAnswers), the
// replay tries no other answer of the subject, and it goes on to the next subject's, until
// outboxFailuresInARow subjects fail in a row. A publish that lost the NATS connection ends the
// replay: the answers wait for the next pass, as they are. A row whose answer does not decode to a
// message of the row's message id is set aside (setAsideStoredAnswer).
func (s *RepairStep) publishOutbox(ctx context.Context) (int64, error) {
	notifications, err := s.Publisher.Bus.NotificationStreamInfo(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the incarnation of the notification stream: %w", err)
	}
	var pending bool
	if err := s.Pool.QueryRow(ctx, `select exists (select from ci_repair_outbox where state = 'pending')`).
		Scan(&pending); err != nil || !pending {
		return notifications.Epoch, err
	}
	copyStream := s.Publisher.CopyStream()
	copies, err := s.Publisher.Bus.CIStreamInfo(ctx, copyStream)
	if err != nil {
		return notifications.Epoch, fmt.Errorf("read the incarnation of the copy stream %s: %w", copyStream, err)
	}
	if copies.Epoch <= 0 {
		return notifications.Epoch, fmt.Errorf("the copy stream %s names no incarnation", copyStream)
	}
	errs := s.dropStoredAnswers(ctx, copyStream, copies.Epoch, notifications.Epoch)
	rows, err := s.selectStoredAnswers(ctx, `state = 'pending' and retry_at <= now() and `+publishableAnswer+`
		order by failures, stored_at, message_id limit $5`,
		copyStream, copies.Epoch, outboxReplayWindow.Microseconds(), notifications.Epoch, outboxPublishesPerPass)
	if err != nil {
		return notifications.Epoch, errors.Join(errs, err)
	}
	failed, inARow := map[string]bool{}, 0
	for _, r := range rows {
		if ctx.Err() != nil {
			break
		}
		if failed[r.subject] {
			continue
		}
		var in contracts.RepairInput
		if err := json.Unmarshal(r.answer, &in); err != nil || contracts.RepairMessageID(in) != r.id {
			if err == nil {
				err = fmt.Errorf("the stored answer decodes to message id %q, its row names %q", contracts.RepairMessageID(in), r.id)
			}
			errs = errors.Join(errs, s.setAsideStoredAnswer(ctx, r, err))
			continue
		}
		_, err := s.publishStored(ctx, []storedAnswer{r}, []contracts.RepairInput{in})
		if lostConnection(err) {
			return notifications.Epoch, errors.Join(errs, err)
		}
		if err != nil {
			failed[r.subject] = true
			errs = errors.Join(errs, s.deferStoredAnswers(ctx, r, err))
			if inARow++; inARow == outboxFailuresInARow {
				s.log().Warn("dispatch ci loss recovery: stored answers wait for the next pass", "failures_in_a_row", inARow)
				break
			}
			continue
		}
		inARow = 0
		s.log().Info("dispatch ci loss recovery: published a stored answer", "message_id", r.id,
			"kind", in.Kind, "repo", in.Repo, "object_id", in.ObjectID)
	}
	return notifications.Epoch, errs
}

// deferStoredAnswers records that the publish of r failed with cause: each pending stored answer of
// r's subject whose retry wait has passed waits outboxRetryWait for its first failure, twice as long
// for each failure before, and at most outboxMostRetryWait.
func (s *RepairStep) deferStoredAnswers(ctx context.Context, r storedAnswer, cause error) error {
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), outboxWriteTimeout)
	defer cancel()
	tag, err := s.Pool.Exec(write, `update ci_repair_outbox set failures = failures + 1,
		retry_at = clock_timestamp() + least($2::bigint * interval '1 microsecond' * power(2::float8, least(failures, 20)::float8),
			$3::bigint * interval '1 microsecond')
		where subject = $1 and state = 'pending' and retry_at <= now()`,
		r.subject, outboxRetryWait.Microseconds(), outboxMostRetryWait.Microseconds())
	s.log().Warn("dispatch ci loss recovery: a stored answer's publish failed, and its subject's answers wait",
		"subject", r.subject, "message_id", r.id, "kind", r.key.kind, "repo", r.debt.object.Repo, "object_id", r.key.id,
		"waiting", tag.RowsAffected(), "error", cause)
	return err
}

// setAsideStoredAnswer sets aside r, whose answer does not decode to its message (cause), so no
// replay selects it again, and ends the lease of its claim 30 minutes after r was stored at the
// latest (retireStoredAnswer), so a pass reads the object again.
func (s *RepairStep) setAsideStoredAnswer(ctx context.Context, r storedAnswer, cause error) error {
	if err := s.retireStoredAnswer(ctx, r, `update ci_repair_outbox set state = 'set_aside' where message_id = $1`, false); err != nil {
		return err
	}
	s.log().Error("dispatch ci loss recovery: a stored answer does not decode to its row's message and is set aside", "message_id", r.id,
		"kind", r.key.kind, "repo", r.debt.object.Repo, "object_id", r.key.id, "error", cause)
	return nil
}

// dropStoredAnswers deletes each pending stored answer a replay may not publish, the oldest first
// and at most outboxPublishesPerPass of them. An answer of a copy stream incarnation other than
// (copyStream, copyEpoch) releases its claim: its boundary names a sequence the intake no longer
// settles. One stored outboxReplayWindow or more before, or by a pass of a notification stream
// incarnation other than notifications, which the broker may have stored and since forgotten, ends
// its claim's lease 30 minutes after it was stored at the latest, so a pass reads the object again.
func (s *RepairStep) dropStoredAnswers(ctx context.Context, copyStream string, copyEpoch, notifications int64) error {
	rows, err := s.selectStoredAnswers(ctx, `state = 'pending' and not (`+publishableAnswer+`)
		order by stored_at, message_id limit $5`,
		copyStream, copyEpoch, outboxReplayWindow.Microseconds(), notifications, outboxPublishesPerPass)
	if err != nil {
		return err
	}
	var errs error
	for _, r := range rows {
		if ctx.Err() != nil {
			break
		}
		other := r.key.stream != copyStream || r.key.epoch != copyEpoch
		if err := s.retireStoredAnswer(ctx, r, `delete from ci_repair_outbox where message_id = $1`, other); err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		reason := "older than the replay window"
		switch {
		case other:
			reason = "another copy stream incarnation"
		case r.notifications != notifications:
			reason = "another notification stream incarnation"
		}
		s.log().Warn("dispatch ci loss recovery: a stored answer is dropped", "reason", reason, "message_id", r.id,
			"kind", r.key.kind, "repo", r.debt.object.Repo, "object_id", r.key.id, "raw_stream", r.key.stream,
			"stream_epoch", r.key.epoch, "notification_epoch", r.notifications, "stored_at", r.storedAt,
			"claim_released", other)
	}
	return errs
}

// retireStoredAnswer, in one transaction, locks the key row of r's claim (lockRepairKeys), runs row
// on r's row, and then, for the claim of r's generation, either releases it (release) or ends its
// lease 30 minutes after r was stored at the latest (CIRepairClaimLease from stored_at); either way
// the claim no longer names a stored answer.
func (s *RepairStep) retireStoredAnswer(ctx context.Context, r storedAnswer, row string, release bool) error {
	k := r.key
	claim := `where (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key) = ($1, $2, $3, $4, $5, $6, $7, $8)
		and claim_gen = $9 and claim_through > 0`
	args := []any{k.stream, k.epoch, k.repo, k.kind, k.id, k.context, k.attempt, k.head, r.gen}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), outboxWriteTimeout)
	defer cancel()
	return pgx.BeginFunc(write, s.Pool, func(tx pgx.Tx) error {
		if err := lockRepairKeys(write, tx, []repairKey{k}); err != nil {
			return err
		}
		if _, err := tx.Exec(write, row, r.id); err != nil {
			return err
		}
		if release {
			_, err := tx.Exec(write, `update ci_receipt_repairs set claim_through = 0, claim_until = null,
				answer_stored_at = null, updated_at = clock_timestamp() `+claim, args...)
			return err
		}
		_, err := tx.Exec(write, `update ci_receipt_repairs
			set claim_until = least(claim_until, $10::timestamptz + $11::bigint * interval '1 microsecond'),
				answer_stored_at = null, updated_at = clock_timestamp() `+claim,
			append(args, r.storedAt, CIRepairClaimLease.Microseconds())...)
		return err
	})
}
