package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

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

// outboxRetryWait is how long a stored answer whose publish failed waits before a pass tries it
// again; each further failure doubles the wait, up to outboxMostRetryWait.
const (
	outboxRetryWait     = 5 * time.Minute
	outboxMostRetryWait = time.Hour
)

// outboxFailuresInARow is how many publishes of stored answers in a row may fail before the pass
// publishes no more of them, as when the broker refuses them all: the rest wait for the next pass,
// and the pass keeps its time for its reads.
const outboxFailuresInARow = 3

// outboxCheckAfter is how long after an answer was stored, once the broker has stored it, a pass
// checks that the CI intake took it or the notification stream holds it.
const outboxCheckAfter = CIRepairClaimLease

// outboxLookupsPerPass is the most claims one pass looks for the answer of on the notification
// stream (checkAnsweredClaims).
const outboxLookupsPerPass = 100

// storedAnswer is a row of ci_repair_outbox, or, with no id, a claim whose lease ended.
type storedAnswer struct {
	id, subject    string
	answer         []byte
	object         lanerepair.Object
	epoch, through int64
	stream         string
	storedAt       time.Time
}

const storedAnswerColumns = `message_id, subject, answer, repo, head_sha, kind, object_id, context, attempt,
	stream_epoch, raw_stream, claimed_through, stored_at`

func (r *storedAnswer) targets() []any {
	return []any{&r.id, &r.subject, &r.answer, &r.object.Repo, &r.object.HeadSHA, &r.object.Kind, &r.object.ID,
		&r.object.Name, &r.object.Attempt, &r.epoch, &r.stream, &r.through, &r.storedAt}
}

// claimOfRow matches a receipt d to the claim that the row o of ci_repair_outbox names.
const claimOfRow = `(d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.raw_stream,
	d.claimed_through) = (o.repo, o.head_sha, o.kind, o.object_id, o.context, o.attempt, o.stream_epoch, o.raw_stream,
	o.claimed_through)`

// publishableAnswer holds of the pending rows a pass may publish: of the copy stream incarnation
// the pass read ($1, $2), stored less than outboxReplayWindow before ($3, in microseconds), and
// stored at or after the notification stream's current incarnation was created ($4): every publish
// of such a row went to the current incarnation, which remembers its message id. The creation time
// is the broker's clock and stored_at PostgreSQL's, so a skew between them moves that boundary by
// the skew.
const publishableAnswer = `raw_stream = $1 and stream_epoch = $2
	and stored_at >= now() - $3::bigint * interval '1 microsecond' and stored_at >= $4`

// storeAnswers stores inputs, the messages that publish the answer of d's read, in ci_repair_outbox
// and ends the read's lease (claimed_at 'infinity'), in one transaction under the object's lock, and
// answers each message's id. From its commit the answer is published by this read or, if this
// process stops first, by a later pass (publishOutbox), and no pass releases the claim for a second
// read while the answer can still be published. Where it fails, the claim keeps its lease and is
// released once the lease lapses.
func (s *RepairStep) storeAnswers(ctx context.Context, d receiptDebt, through int64, subject string,
	inputs []contracts.RepairInput) ([]string, error) {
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
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptReleaseTimeout)
	defer cancel()
	return ids, pgx.BeginFunc(write, s.Pool, func(tx pgx.Tx) error {
		if err := lockReceiptObject(write, tx, receiptLockKey(stream, d.epoch, o)); err != nil {
			return err
		}
		if _, err := tx.Exec(write, `insert into ci_repair_outbox (message_id, subject, answer, repo, head_sha, kind,
				object_id, context, attempt, stream_epoch, raw_stream, claimed_through)
			select t.id, $3, t.answer, $4, $5, $6, $7, $8, $9, $10, $11, $12
			from unnest($1::text[], $2::bytea[]) as t(id, answer)
			on conflict (message_id) do nothing`,
			ids, answers, subject, o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, d.epoch, stream, through); err != nil {
			return err
		}
		_, err := tx.Exec(write, `update ci_receipt_debts set claimed_at = 'infinity'
			where repo = $1 and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
				and stream_epoch = $7 and claimed_through = $8 and raw_stream = $9`,
			o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, d.epoch, through, stream)
		return err
	})
}

// publishStored publishes inputs, stored under ids (storeAnswers), on subject, and once the broker
// has stored every one marks their rows published and clears their answers; the rows stay while
// their claim does (checkAnsweredClaims). A publish that fails leaves the rows pending.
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
	_, err := s.Pool.Exec(write, `update ci_repair_outbox set state = 'published', answer = ''::bytea
		where message_id = any($1) and state = 'pending'`, ids)
	return err
}

// publishOutbox publishes, oldest first and at most CIRepairMostReadsPerPass of them, the pending
// stored answers whose retry wait has passed, each under the message id it was stored with, which
// the notification stream's duplicate window keeps to one copy, and marks each published once the
// broker has stored it. It first reads the incarnations of the copy stream and of the notification
// stream, and publishes only an answer of the copy stream's current incarnation stored within
// outboxReplayWindow and after the notification stream's incarnation began (publishableAnswer); it
// drops the others (dropStoredAnswers). A row whose publish fails waits outboxRetryWait, doubled for
// each failure before, and the pass goes on to the next row, until outboxFailuresInARow fail in a
// row. A row whose answer does not decode is set aside (setAsideStoredAnswer).
func (s *RepairStep) publishOutbox(ctx context.Context) error {
	var pending bool
	if err := s.Pool.QueryRow(ctx, `select exists (select 1 from ci_repair_outbox where state = 'pending')`).
		Scan(&pending); err != nil || !pending {
		return err
	}
	copyStream := s.Publisher.CopyStream()
	copies, err := s.Publisher.Bus.CIStreamInfo(ctx, copyStream)
	if err != nil {
		return fmt.Errorf("read the incarnation of the copy stream %s: %w", copyStream, err)
	}
	if copies.Epoch <= 0 {
		return fmt.Errorf("the copy stream %s names no incarnation", copyStream)
	}
	notifications, err := s.Publisher.Bus.NotificationStreamInfo(ctx)
	if err != nil {
		return fmt.Errorf("read the incarnation of the notification stream: %w", err)
	}
	since := time.UnixMicro(notifications.Epoch)
	errs := s.dropStoredAnswers(ctx, copyStream, copies.Epoch, since)
	rows, err := collect(ctx, s.Pool, `select `+storedAnswerColumns+` from ci_repair_outbox
		where state = 'pending' and retry_at <= now() and `+publishableAnswer+`
		order by stored_at, message_id limit $5`,
		(*storedAnswer).targets, copyStream, copies.Epoch, outboxReplayWindow.Microseconds(), since, CIRepairMostReadsPerPass)
	if err != nil {
		return errors.Join(errs, err)
	}
	inARow := 0
	for _, r := range rows {
		if ctx.Err() != nil {
			break
		}
		var in contracts.RepairInput
		if err := json.Unmarshal(r.answer, &in); err != nil {
			errs = errors.Join(errs, s.setAsideStoredAnswer(ctx, r, err))
			continue
		}
		if err := s.publishStored(ctx, r.subject, []string{r.id}, []contracts.RepairInput{in}); err != nil {
			errs = errors.Join(errs, s.deferStoredAnswer(ctx, r, err))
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
	return errs
}

// deferStoredAnswer records that the publish of r failed with cause: r waits outboxRetryWait for
// its first failure, twice as long for each failure before, and at most outboxMostRetryWait.
func (s *RepairStep) deferStoredAnswer(ctx context.Context, r storedAnswer, cause error) error {
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptReleaseTimeout)
	defer cancel()
	var failures int64
	var retryAt time.Time
	err := s.Pool.QueryRow(write, `update ci_repair_outbox set failures = failures + 1,
		retry_at = now() + least($2::bigint * interval '1 microsecond' * power(2, least(failures, 20)),
			$3::bigint * interval '1 microsecond')
		where message_id = $1 and state = 'pending' returning failures, retry_at`,
		r.id, outboxRetryWait.Microseconds(), outboxMostRetryWait.Microseconds()).Scan(&failures, &retryAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	s.log().Warn("dispatch ci loss recovery: a stored answer's publish failed and waits", "message_id", r.id,
		"kind", r.object.Kind, "repo", r.object.Repo, "object_id", r.object.ID, "failures", failures,
		"retry_at", retryAt, "error", cause)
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
// settles. One stored outboxReplayWindow or more before, or before since, which the broker may have
// stored and since forgotten, gives its claim a lease from when it was stored, so the pass that
// finds the lease lapsed keeps the claim where the stream holds the answer and otherwise releases
// it and reads the object again.
func (s *RepairStep) dropStoredAnswers(ctx context.Context, copyStream string, copyEpoch int64, since time.Time) error {
	rows, err := collect(ctx, s.Pool, `select `+storedAnswerColumns+` from ci_repair_outbox
		where state = 'pending' and not (`+publishableAnswer+`) order by stored_at, message_id limit $5`,
		(*storedAnswer).targets, copyStream, copyEpoch, outboxReplayWindow.Microseconds(), since, CIRepairMostReadsPerPass)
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
		reason := "the broker may have forgotten its message id"
		if other {
			reason = "another copy stream incarnation"
		}
		s.log().Warn("dispatch ci loss recovery: a stored answer is dropped", "reason", reason, "message_id", r.id,
			"kind", r.object.Kind, "repo", r.object.Repo, "object_id", r.object.ID, "raw_stream", r.stream,
			"stream_epoch", r.epoch, "stored_at", r.storedAt, "claim_released", other)
	}
	return errs
}

// checkAnsweredClaims looks for the answers of claims whose lease ended ('infinity') and that do not
// settle their receipts yet, so a claim whose answer was lost does not hold its receipt for good. It
// first deletes each published row whose claim no longer stands, and marks checked each published
// row stored outboxCheckAfter or more before whose message the CI intake applied or parked. Then,
// for at most outboxLookupsPerPass claims in all, it looks for the answer on the notification
// stream (storedRepairAnswer): of each other published row stored outboxCheckAfter or more before,
// oldest first, and of each claim at 'infinity' of an uncovered receipt of the copy stream with no
// row at all. Where the stream holds the answer, the row is marked checked, or a checked row is
// recorded for the claim, so no later pass looks again; where it does not, the claim is released,
// so its receipt is owed again, and the row deleted. A claim whose lookup or write fails is left
// for the next pass.
func (s *RepairStep) checkAnsweredClaims(ctx context.Context) error {
	if _, err := s.Pool.Exec(ctx, `delete from ci_repair_outbox o where o.state in ('published', 'checked')
		and not exists (select 1 from ci_receipt_debts d where `+claimOfRow+`
			and d.claimed_at = 'infinity' and d.claimed_through > d.answered_through)`); err != nil {
		return err
	}
	after := outboxCheckAfter.Microseconds()
	if _, err := s.Pool.Exec(ctx, `update ci_repair_outbox o set state = 'checked'
		where o.state = 'published' and o.stored_at < now() - $1::bigint * interval '1 microsecond'
			and (exists (select 1 from applied_deliveries a where a.delivery_id = o.message_id)
				or exists (select 1 from ci_event_parked p where p.delivery = o.message_id))`, after); err != nil {
		return err
	}
	published, err := collect(ctx, s.Pool, `select `+storedAnswerColumns+` from ci_repair_outbox
		where state = 'published' and stored_at < now() - $1::bigint * interval '1 microsecond'
		order by stored_at, message_id limit $2`, (*storedAnswer).targets, after, outboxLookupsPerPass)
	if err != nil {
		return err
	}
	stream := s.Publisher.CopyStream()
	var claims []storedAnswer
	if left := outboxLookupsPerPass - len(published); left > 0 {
		claims, err = collect(ctx, s.Pool, `select distinct d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt,
				d.stream_epoch, d.claimed_through
			from ci_receipt_debts d
			where d.raw_stream = $1 and d.claimed_at = 'infinity' and d.claimed_through > d.answered_through
				and exists (select 1 from ci_receipt_uncovered u where
					(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch, u.delivery_guid) =
					(d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid))
				and not exists (select 1 from ci_repair_outbox o where `+claimOfRow+`)
			order by 1, 2, 3, 4, 5, 6, 7, 8 limit $2`, func(c *storedAnswer) []any {
			return []any{&c.object.Repo, &c.object.HeadSHA, &c.object.Kind, &c.object.ID, &c.object.Name, &c.object.Attempt,
				&c.epoch, &c.through}
		}, stream, left)
		if err != nil {
			return err
		}
	}
	var errs error
	for _, r := range published {
		errs = errors.Join(errs, s.checkAnswer(ctx, r, `update ci_repair_outbox set state = 'checked' where message_id = $1`))
	}
	for _, c := range claims {
		c.stream = stream
		owner, repo, _ := strings.Cut(c.object.Repo, "/")
		c.subject = contracts.GithubCIRepairSubject(owner, repo)
		errs = errors.Join(errs, s.checkAnswer(ctx, c, ``))
	}
	return errs
}

// checkAnswer looks for the answer of r's claim on the notification stream. Where the stream holds
// it, it runs held on r's row, or, for a claim with no row (held ""), records a checked row of the
// claim; where it does not, it releases the claim, where its lease ended, and deletes r's row.
func (s *RepairStep) checkAnswer(ctx context.Context, r storedAnswer, held string) error {
	o := r.object
	stored, err := s.storedRepairAnswer(ctx, o, r.epoch, r.through)
	if err != nil {
		s.log().Warn("dispatch ci loss recovery: an answered claim stays until its answer can be looked for",
			"kind", o.Kind, "repo", o.Repo, "object_id", o.ID, "error", err)
		return nil
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptReleaseTimeout)
	defer cancel()
	switch {
	case stored && r.id != "":
		_, err = s.Pool.Exec(write, held, r.id)
		return err
	case stored:
		_, err = s.Pool.Exec(write, `insert into ci_repair_outbox (message_id, subject, answer, repo, head_sha, kind,
				object_id, context, attempt, stream_epoch, raw_stream, claimed_through, state)
			values ($1, $2, ''::bytea, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'checked')
			on conflict (message_id) do nothing`,
			fmt.Sprintf("answered:%s:%d:%s:%s:%s:%d:%d:%q:%d", r.stream, r.epoch, o.Kind, o.Repo, o.HeadSHA, o.ID, o.Attempt,
				o.Name, r.through),
			r.subject, o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, r.epoch, r.stream, r.through)
		return err
	}
	row := ``
	if r.id != "" {
		row = `delete from ci_repair_outbox where message_id = $1`
	}
	if err := s.retireStoredAnswer(ctx, r, row, true); err != nil {
		return err
	}
	s.log().Warn("dispatch ci loss recovery: released an answered claim whose answer is lost", "kind", o.Kind,
		"repo", o.Repo, "sha", o.HeadSHA, "object_id", o.ID, "attempt", o.Attempt, "context", o.Name,
		"message_id", r.id)
	return nil
}

// retireStoredAnswer, in one transaction under the object's lock, runs row on r's row (none where
// row is "") and then, where r's claim's lease ended ('infinity'), releases the claim (release) or
// gives it a lease from when r was stored.
func (s *RepairStep) retireStoredAnswer(ctx context.Context, r storedAnswer, row string, release bool) error {
	o := r.object
	set := `claimed_through = 0, claimed_at = null`
	args := []any{o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, r.epoch, r.stream, r.through}
	if !release {
		set, args = `claimed_at = $10`, append(args, r.storedAt)
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptReleaseTimeout)
	defer cancel()
	return pgx.BeginFunc(write, s.Pool, func(tx pgx.Tx) error {
		if err := lockReceiptObject(write, tx, receiptLockKey(r.stream, r.epoch, o)); err != nil {
			return err
		}
		if row != "" {
			if _, err := tx.Exec(write, row, r.id); err != nil {
				return err
			}
		}
		_, err := tx.Exec(write, `update ci_receipt_debts set `+set+`
			where repo = $1 and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
				and stream_epoch = $7 and raw_stream = $8 and claimed_through = $9 and claimed_at = 'infinity'`, args...)
		return err
	})
}
