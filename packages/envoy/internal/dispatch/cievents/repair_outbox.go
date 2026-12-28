//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

// outboxReplayMargin is the margin outboxReplayWindow keeps below the broker's duplicate window: it
// covers the time a publish takes to reach the broker after the pass judged its row's age, and any
// difference between the rates of PostgreSQL's clock, which stamps stored_at and measures the age,
// and the broker's, which measures the window.
const outboxReplayMargin = time.Hour

// outboxReplayWindow is how long after it was stored a stored answer may still be published again:
// the notification stream's duplicate window (contracts.DeliveryDuplicateWindow, 72 hours) less
// outboxReplayMargin, 71 hours. Every publish of a row follows its stored_at, so the broker still
// remembers the message id of any copy it took of a row younger than this, and keeps a second
// publish to one copy.
const outboxReplayWindow = contracts.DeliveryDuplicateWindow - outboxReplayMargin

// outboxRetryWait is how long the stored answers of a subject whose publish failed wait before a
// pass tries them again; each further failure doubles the wait, up to outboxMostRetryWait.
const (
	outboxRetryWait     = 5 * time.Minute
	outboxMostRetryWait = time.Hour
)

// outboxFailuresInARow is how many subjects' publishes in a row may fail before the pass publishes
// no more stored answers, as when the broker refuses every publish: the rest wait for the next pass,
// and the pass keeps its time for its reads.
const outboxFailuresInARow = 3

// outboxCheckAfter is how long after the broker stored an answer, and after each look that found it
// on the notification stream, a pass looks for it again while the CI intake has not taken its
// message.
const outboxCheckAfter = CIRepairClaimLease

// outboxLookupsPerPass is the most answers one pass looks for on the notification stream
// (checkAnsweredClaims): at most half of them of published rows, and the rest of claims with no row.
const outboxLookupsPerPass = 100

// storedAnswer is a row of ci_repair_outbox, or, with no id, a claim whose lease ended.
type storedAnswer struct {
	id, subject    string
	answer         []byte
	object         lanerepair.Object
	epoch, through int64
	stream         string
	notifications  int64
	storedAt       time.Time
}

const storedAnswerColumns = `message_id, subject, answer, repo, head_sha, kind, object_id, context, attempt,
	stream_epoch, raw_stream, claimed_through, notification_epoch, stored_at`

func (r *storedAnswer) targets() []any {
	return []any{&r.id, &r.subject, &r.answer, &r.object.Repo, &r.object.HeadSHA, &r.object.Kind, &r.object.ID,
		&r.object.Name, &r.object.Attempt, &r.epoch, &r.stream, &r.through, &r.notifications, &r.storedAt}
}

// claimOfRow matches a receipt d to the claim that the row o of ci_repair_outbox names.
const claimOfRow = `(d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.raw_stream,
	d.claimed_through) = (o.repo, o.head_sha, o.kind, o.object_id, o.context, o.attempt, o.stream_epoch, o.raw_stream,
	o.claimed_through)`

// publishableAnswer holds of the pending rows a pass may publish: of the copy stream incarnation
// the pass read ($1, $2), stored less than outboxReplayWindow before ($3, in microseconds), and
// stored by a pass that began in the notification stream's current incarnation ($4): any copy the
// broker took of such a row is in the current incarnation, which remembers its message id.
const publishableAnswer = `raw_stream = $1 and stream_epoch = $2
	and stored_at >= now() - $3::bigint * interval '1 microsecond' and notification_epoch = $4`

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

// storeAnswers stores inputs, the messages that publish the answer of d's read, in ci_repair_outbox
// and, where endLease, ends the read's lease (claimed_at 'infinity', lease_through its boundary), in
// one transaction under the object's lock, and answers each message's id. From its commit the answer
// is published by this read or, if this process stops first, by a later pass (publishOutbox), and no
// pass releases the claim for a second read while the answer can still be published. Where it fails,
// or for an answer that keeps its lease (a server error's), the claim keeps its lease and is released
// once the lease lapses, unless the stream holds an answer that counts (storedAnswerOf).
func (s *RepairStep) storeAnswers(ctx context.Context, d receiptDebt, through int64, subject string,
	inputs []contracts.RepairInput, endLease bool) ([]string, error) {
	o, stream := d.object, s.Publisher.CopyStream()
	ids := make([]string, len(inputs))
	answers := make([][]byte, len(inputs))
	for i, in := range inputs {
		answer, err := json.Marshal(in)
		if err != nil {
			return nil, fmt.Errorf("store the answer of %s %d of %s: %w", o.Kind, o.ID, o.Repo, err)
		}
		ids[i], answers[i] = contracts.RepairMessageID(in), answer
	}
	notifications, err := s.notificationEpoch(ctx)
	if err != nil {
		return nil, err
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptReleaseTimeout)
	defer cancel()
	return ids, pgx.BeginFunc(write, s.Pool, func(tx pgx.Tx) error {
		if err := lockReceiptObject(write, tx, receiptLockKey(stream, d.epoch, o)); err != nil {
			return err
		}
		if _, err := tx.Exec(write, `insert into ci_repair_outbox (message_id, subject, answer, repo, head_sha, kind,
				object_id, context, attempt, stream_epoch, raw_stream, claimed_through, notification_epoch)
			select t.id, $3, t.answer, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13
			from unnest($1::text[], $2::bytea[]) as t(id, answer)
			on conflict (message_id) do nothing`,
			ids, answers, subject, o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, d.epoch, stream, through,
			notifications); err != nil {
			return err
		}
		if !endLease {
			return nil
		}
		_, err := tx.Exec(write, `update ci_receipt_debts set claimed_at = 'infinity', lease_through = $8
			where repo = $1 and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
				and stream_epoch = $7 and claimed_through = $8 and raw_stream = $9`,
			o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, d.epoch, through, stream)
		return err
	})
}

// publishStored publishes inputs, stored under ids (storeAnswers), on subject, and once the broker
// has stored every one marks their rows published, clears their answers, and sets when a pass looks
// for them on the notification stream, outboxCheckAfter on; the rows stay while their claim does
// (checkAnsweredClaims). A publish that fails leaves the rows pending.
func (s *RepairStep) publishStored(ctx context.Context, subject string, ids []string, inputs []contracts.RepairInput) error {
	if s.publishRefused != nil {
		if err := s.publishRefused(subject); err != nil {
			return err
		}
	}
	if _, _, err := s.Publisher.PublishInputs(ctx, subject, inputs); err != nil {
		return err
	}
	if s.stopAfterStore != nil && s.stopAfterStore() {
		return nil
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptReleaseTimeout)
	defer cancel()
	_, err := s.Pool.Exec(write, `update ci_repair_outbox set state = 'published', answer = ''::bytea,
			retry_at = now() + $2::bigint * interval '1 microsecond'
		where message_id = any($1) and state = 'pending'`, ids, outboxCheckAfter.Microseconds())
	return err
}

// publishOutbox reads the notification stream's incarnation, which it answers, so the pass's stores
// record it, and then publishes, at most CIRepairMostReadsPerPass of them, the pending stored answers
// whose retry wait has passed, those whose publish failed fewest times first and then the oldest,
// each under the message id it was stored with, which the notification stream's duplicate window
// keeps to one copy, and marks each published once the broker has stored it. It publishes only an
// answer of the copy stream's current incarnation stored within outboxReplayWindow by a pass of the
// notification stream's current incarnation (publishableAnswer), and drops the others
// (dropStoredAnswers). Where a publish fails, the pending answers of its subject whose retry wait has
// passed wait again (deferStoredAnswers), the pass tries no other answer of the subject, and it goes
// on to the next subject's, until outboxFailuresInARow subjects fail in a row. A publish that lost
// the NATS connection ends the publishes: the answers wait for the next pass, as they are. A row
// whose answer does not decode is set aside (setAsideStoredAnswer). No NATS call waits for a
// connection that is down (bus.WithLockHeld).
func (s *RepairStep) publishOutbox(ctx context.Context) (int64, error) {
	ctx = bus.WithLockHeld(ctx)
	notifications, err := s.Publisher.Bus.NotificationStreamInfo(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the incarnation of the notification stream: %w", err)
	}
	var pending bool
	if err := s.Pool.QueryRow(ctx, `select exists (select 1 from ci_repair_outbox where state = 'pending')`).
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
	rows, err := collect(ctx, s.Pool, `select `+storedAnswerColumns+` from ci_repair_outbox
		where state = 'pending' and retry_at <= now() and `+publishableAnswer+`
		order by failures, stored_at, message_id limit $5`,
		(*storedAnswer).targets, copyStream, copies.Epoch, outboxReplayWindow.Microseconds(), notifications.Epoch,
		CIRepairMostReadsPerPass)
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
		if err := json.Unmarshal(r.answer, &in); err != nil {
			errs = errors.Join(errs, s.setAsideStoredAnswer(ctx, r, err))
			continue
		}
		err := s.publishStored(ctx, r.subject, []string{r.id}, []contracts.RepairInput{in})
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
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptReleaseTimeout)
	defer cancel()
	tag, err := s.Pool.Exec(write, `update ci_repair_outbox set failures = failures + 1,
		retry_at = now() + least($2::bigint * interval '1 microsecond' * power(2, least(failures, 20)),
			$3::bigint * interval '1 microsecond')
		where subject = $1 and state = 'pending' and retry_at <= now()`,
		r.subject, outboxRetryWait.Microseconds(), outboxMostRetryWait.Microseconds())
	s.log().Warn("dispatch ci loss recovery: a stored answer's publish failed, and its subject's answers wait",
		"subject", r.subject, "message_id", r.id, "kind", r.object.Kind, "repo", r.object.Repo, "object_id", r.object.ID,
		"waiting", tag.RowsAffected(), "error", cause)
	return err
}

// setAsideStoredAnswer sets aside r, whose answer does not decode (cause), so no pass selects it
// again, and gives its claim a lease from when it was stored, so the pass that finds the lease
// lapsed keeps the claim where the stream holds the answer and otherwise releases it and reads the
// object again.
func (s *RepairStep) setAsideStoredAnswer(ctx context.Context, r storedAnswer, cause error) error {
	if err := s.retireStoredAnswer(ctx, r, `update ci_repair_outbox set state = 'set_aside' where message_id = $1`, false); err != nil {
		return err
	}
	s.log().Error("dispatch ci loss recovery: a stored answer does not decode and is set aside", "message_id", r.id,
		"kind", r.object.Kind, "repo", r.object.Repo, "object_id", r.object.ID, "error", cause)
	return nil
}

// dropStoredAnswers deletes each pending stored answer a pass may not publish, the oldest first and
// at most CIRepairMostReadsPerPass of them, and hands its claim, where its lease ended, back to the
// handling of a read whose answer is unknown. An answer of a copy stream incarnation other than
// (copyStream, copyEpoch) releases its claim: its boundary names a sequence the intake no longer
// settles. One stored outboxReplayWindow or more before, or by a pass of a notification stream
// incarnation other than notifications, which the broker may have stored and since forgotten, gives
// its claim a lease from when it was stored, so the pass that finds the lease lapsed keeps the claim
// where the stream holds the answer and otherwise releases it and reads the object again.
func (s *RepairStep) dropStoredAnswers(ctx context.Context, copyStream string, copyEpoch, notifications int64) error {
	rows, err := collect(ctx, s.Pool, `select `+storedAnswerColumns+` from ci_repair_outbox
		where state = 'pending' and not (`+publishableAnswer+`) order by stored_at, message_id limit $5`,
		(*storedAnswer).targets, copyStream, copyEpoch, outboxReplayWindow.Microseconds(), notifications,
		CIRepairMostReadsPerPass)
	if err != nil {
		return err
	}
	var errs error
	for _, r := range rows {
		other := r.stream != copyStream || r.epoch != copyEpoch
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
			"kind", r.object.Kind, "repo", r.object.Repo, "object_id", r.object.ID, "raw_stream", r.stream,
			"stream_epoch", r.epoch, "notification_epoch", r.notifications, "stored_at", r.storedAt,
			"claim_released", other)
	}
	return errs
}

// checkAnsweredClaims looks for the answers of claims whose lease ended ('infinity') and that do not
// settle their receipts yet, so a claim whose answer was lost does not hold its receipt for good. It
// first deletes each published or checked row whose claim no longer stands, and marks checked each
// pending or published row whose message the CI intake applied or parked: that claim stays. Then it
// looks for answers on the notification stream (checkAnswer), for at most outboxLookupsPerPass
// claims: of the published rows whose look is due (retry_at), at most half of them, the earliest due
// first; and of the claims at 'infinity' with a lease of their own (lease_through) of an uncovered
// receipt of the copy stream with no row but a set-aside one, each from its answerStart, the earliest
// time its read's answer can have been stored. Where the stream holds the answer, the row's next look
// comes outboxCheckAfter later, or, for a claim with no row, a published row is recorded for it,
// stored at that start, as it has no message id the intake's records name; where it does not, the
// claim is released, so its receipt is owed again, and the row deleted. A claim whose look is not
// over, or fails, or whose write fails, is left for the next pass. The looks start only in the first
// 1/receiptAnswerSearchShare of the time to ctx's deadline, and end at the first that lost the NATS
// connection. A pass under the delivery-reconcile lease runs it before publishOutbox, so a pending
// row the intake took is marked before a pass may drop it.
func (s *RepairStep) checkAnsweredClaims(ctx context.Context) error {
	if _, err := s.Pool.Exec(ctx, `delete from ci_repair_outbox o where o.state in ('published', 'checked')
		and not exists (select 1 from ci_receipt_debts d where `+claimOfRow+`
			and d.claimed_at = 'infinity' and d.claimed_through > d.answered_through)`); err != nil {
		return err
	}
	if _, err := s.Pool.Exec(ctx, `update ci_repair_outbox o set state = 'checked', answer = ''::bytea
		where o.state in ('pending', 'published')
			and (exists (select 1 from applied_deliveries a where a.delivery_id = o.message_id)
				or exists (select 1 from ci_event_parked p where p.delivery = o.message_id))`); err != nil {
		return err
	}
	looks, err := collect(ctx, s.Pool, `select `+storedAnswerColumns+` from ci_repair_outbox
		where state = 'published' and retry_at <= now() order by retry_at, message_id limit $1`,
		(*storedAnswer).targets, outboxLookupsPerPass/2)
	if err != nil {
		return err
	}
	stream := s.Publisher.CopyStream()
	claims, err := collect(ctx, s.Pool, `select distinct d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt,
			d.stream_epoch, d.claimed_through, coalesce((select `+answerStart+` from ci_receipt_debts e
				where (e.repo, e.head_sha, e.kind, e.object_id, e.context, e.attempt, e.stream_epoch, e.raw_stream,
					e.claimed_through) = (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch,
					d.raw_stream, d.claimed_through) and e.claimed_through > e.answered_through), $3)
		from ci_receipt_debts d
		where d.raw_stream = $1 and d.claimed_at = 'infinity' and d.lease_through = d.claimed_through
			and d.claimed_through > d.answered_through
			and exists (select 1 from ci_receipt_uncovered u where
				(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch, u.delivery_guid) =
				(d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid))
			and not exists (select 1 from ci_repair_outbox o where `+claimOfRow+` and o.state <> 'set_aside')
		order by 1, 2, 3, 4, 5, 6, 7, 8 limit $2`, func(c *storedAnswer) []any {
		return []any{&c.object.Repo, &c.object.HeadSHA, &c.object.Kind, &c.object.ID, &c.object.Name, &c.object.Attempt,
			&c.epoch, &c.through, &c.storedAt}
	}, stream, outboxLookupsPerPass-len(looks), answeredLongAgo)
	if err != nil {
		return err
	}
	for _, c := range claims {
		o := c.object
		owner, repo, _ := strings.Cut(o.Repo, "/")
		c.stream, c.subject, c.storedAt = stream, contracts.GithubCIRepairSubject(owner, repo), time.Now()
		c.id = fmt.Sprintf("answered:%s:%d:%s:%s:%s:%d:%d:%q:%d", c.stream, c.epoch, o.Kind, o.Repo, o.HeadSHA, o.ID,
			o.Attempt, o.Name, c.through)
		looks = append(looks, c)
	}
	looked := make(map[answerSearchKey]bool, len(looks))
	for _, r := range looks {
		looked[answerSearchKey{r.object, r.epoch, r.through}] = true
	}
	s.mu.Lock()
	maps.DeleteFunc(s.answerLooks, func(key answerSearchKey, _ answerSearch) bool { return !looked[key] })
	s.mu.Unlock()
	var until time.Time
	if deadline, ok := ctx.Deadline(); ok {
		now := time.Now()
		until = now.Add(deadline.Sub(now) / receiptAnswerSearchShare)
	}
	var errs error
	for i, r := range looks {
		bound := time.Now().Add(receiptAnswerSearchWait)
		if !until.IsZero() {
			if !time.Now().Before(until) {
				s.log().Info("dispatch ci loss recovery: answered claims wait for the next pass", "claims", len(looks)-i)
				break
			}
			bound = earliest(bound, until)
		}
		err := s.checkAnswer(ctx, r, bound)
		errs = errors.Join(errs, err)
		if lostConnection(err) {
			break
		}
	}
	return errs
}

// answeredLongAgo is where the look for the answer of a claim with no row starts where its
// answerStart is unknown (checkAnsweredClaims): the look reads the repository's repair subject from
// its first message.
var answeredLongAgo = time.Unix(0, 0).UTC()

// checkAnswer goes on with the look for the answer of r's claim on the notification stream
// (searchStoredAnswer over s.answerLooks), from s.answerClockSkew() before r was stored, until bound.
// Where the stream holds it, r's row, a published one, is looked for again outboxCheckAfter later,
// and is recorded so where it has none; where it does not, it releases the claim, where its lease
// ended, and deletes r's row. A look not over waits for the next pass. It answers an error that lost
// the NATS connection.
func (s *RepairStep) checkAnswer(ctx context.Context, r storedAnswer, bound time.Time) error {
	o := r.object
	search, cancel := context.WithDeadline(ctx, bound)
	stored, over, err := s.searchStoredAnswer(search, &s.answerLooks, o, r.epoch, r.through, r.storedAt)
	bounded := search.Err() != nil
	cancel()
	switch {
	case err != nil && !bounded:
		s.log().Warn("dispatch ci loss recovery: an answered claim stays until its answer can be looked for",
			"kind", o.Kind, "repo", o.Repo, "object_id", o.ID, "error", err)
		if lostConnection(err) {
			return err
		}
		return nil
	case !over:
		s.log().Info("dispatch ci loss recovery: an answered claim's answer is looked for again in the next pass",
			"kind", o.Kind, "repo", o.Repo, "object_id", o.ID)
		return nil
	}
	if stored {
		write, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptReleaseTimeout)
		defer cancel()
		_, err = s.Pool.Exec(write, `insert into ci_repair_outbox (message_id, subject, answer, repo, head_sha, kind,
				object_id, context, attempt, stream_epoch, raw_stream, claimed_through, notification_epoch, state, retry_at,
				stored_at)
			values ($1, $2, ''::bytea, $3, $4, $5, $6, $7, $8, $9, $10, $11, 0, 'published',
				now() + $12::bigint * interval '1 microsecond', $13)
			on conflict (message_id) do update set retry_at = excluded.retry_at where ci_repair_outbox.state = 'published'`,
			r.id, r.subject, o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, r.epoch, r.stream, r.through,
			outboxCheckAfter.Microseconds(), r.storedAt)
		return err
	}
	if err := s.retireStoredAnswer(ctx, r, `delete from ci_repair_outbox where message_id = $1`, true); err != nil {
		return err
	}
	s.log().Warn("dispatch ci loss recovery: released an answered claim whose answer is lost", "kind", o.Kind,
		"repo", o.Repo, "sha", o.HeadSHA, "object_id", o.ID, "attempt", o.Attempt, "context", o.Name,
		"message_id", r.id)
	return nil
}

// retireStoredAnswer, in one transaction under the object's lock, runs row on r's row and then,
// where r's claim's lease ended ('infinity'), releases the claim (release), moving each range cursor
// past a released receipt back to it (rewindLossCursors), or gives it a lease of its own from when r
// was stored.
func (s *RepairStep) retireStoredAnswer(ctx context.Context, r storedAnswer, row string, release bool) error {
	o := r.object
	claim := `where repo = $1 and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
		and stream_epoch = $7 and raw_stream = $8 and claimed_through = $9 and claimed_at = 'infinity'`
	args := []any{o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, r.epoch, r.stream, r.through}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptReleaseTimeout)
	defer cancel()
	return pgx.BeginFunc(write, s.Pool, func(tx pgx.Tx) error {
		if err := lockReceiptObject(write, tx, receiptLockKey(r.stream, r.epoch, o)); err != nil {
			return err
		}
		if _, err := tx.Exec(write, row, r.id); err != nil {
			return err
		}
		if !release {
			_, err := tx.Exec(write, `update ci_receipt_debts set claimed_at = $10, lease_through = claimed_through `+claim,
				append(args, r.storedAt)...)
			return err
		}
		released, err := collect(write, tx, `update ci_receipt_debts set claimed_through = 0, claimed_at = null,
			lease_through = null, answer_after = null `+claim+` returning raw_seq, coalesce(receipt_seq, 0), delivery_guid`,
			func(p *lossPosition) []any { return []any{&p.raw, &p.receipt, &p.guid} }, args...)
		if err != nil {
			return err
		}
		return rewindLossCursors(write, tx, r.epoch, released)
	})
}
