package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubauthorityevents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// AuthorityRetryChannel wakes the intake when a saved access event is added or made due.
const AuthorityRetryChannel = "dispatch_delivery_authority_retry"

var authorityRetryKinds = []string{
	githubauthorityevents.KindRepository, githubauthorityevents.KindInstallation,
	githubauthorityevents.KindInstallationRepositories, githubauthorityevents.KindAuthorization,
}

type authorityRetryKey struct{}

const authorityMarker = `fallback as (
	select delivery_guid, attempts, terminal, subject, payload, issued_at, last_error
	from delivery_authority_retry_attempts where delivery_guid = $1 for update
)`

const stoppedAuthority = `stopped as (
	select attempts, subject, payload, issued_at, last_error from fallback where terminal
	union all
	select attempts, subject, payload, (extract(epoch from received_at) * 1000)::bigint, coalesce(last_error, '')
	from delivery_owed_envelopes where delivery_guid = $1 and next_attempt_at = 'infinity'
		and not exists (select from fallback where terminal)
)`

type authorityWrite struct {
	Attempts         int64
	Terminal, Replay bool
	Subject, Payload string
	IssuedAt         int64
	LastError        string
}

func (in *Intake) reportStoppedAuthority(ctx context.Context, id string, stopped authorityWrite) {
	in.tuning.log.Error(eventGivenUpLine, "delivery_guid", id, "subject", stopped.Subject,
		"stream_seq", streamSeqOf(ctx), "part", partAuthority, "delivery", stopped.Attempts,
		"error", stopped.LastError, "payload", stopped.Payload, "issued_at", stopped.IssuedAt, "replay", true)
	in.outcomes.count(partAuthority, outcomeGaveUp)
}

func (in *Intake) claimAuthorityEffect(ctx context.Context, tx pgx.Tx) (bool, error) {
	fromSaved := ctx.Value(authorityRetryKey{}) != nil
	id := deliveryIDOf(ctx)
	var result authorityWrite
	err := tx.QueryRow(ctx, `with `+authorityMarker+`,
		`+stoppedAuthority+`,
		applied as (
			select from applied_deliveries where delivery_id = $1 and effect = $2
		), claimed as (
			insert into applied_deliveries (delivery_id, effect)
			select $1, $2 where not exists (select from stopped)
				and ($3::boolean or not exists (select from delivery_owed_envelopes where delivery_guid = $1))
			on conflict (delivery_id, effect) do nothing
			returning delivery_id
		), cleared as (
			delete from delivery_authority_retry_attempts where not terminal
				and delivery_guid in (select delivery_id from claimed)
		)
		select 0::bigint, false, '', '', 0::bigint, '' from claimed
		union all
		select attempts, true, subject, payload, issued_at, last_error
		from stopped where not exists (select from applied)`, id, effectGitHubAuthority, fromSaved).
		Scan(&result.Attempts, &result.Replay, &result.Subject, &result.Payload, &result.IssuedAt, &result.LastError)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if result.Replay {
		in.reportStoppedAuthority(ctx, id, result)
		return false, nil
	}
	return true, nil
}

func (in *Intake) settleAuthority(ctx context.Context, msg *natsgo.Msg, envelope *listenerwire.Envelope, failed partFailure) deliverEnd {
	if ctx.Err() != nil {
		return deliverHandBack
	}
	delivered, brokerSpent := headWriteDeliveriesSpent(in.tuning.log, msg, in.tuning.headWriteMaxDeliveries)
	attempts := max(1, int64(delivered))
	terminal := fateOf(failed, false) == giveUp
	failure := githubapp.ShownErr(failed.err).Error()
	log := in.tuning.log.With("delivery_guid", envelope.SourceEventID, "subject", msg.Subject,
		"stream_seq", streamSeqOf(ctx), "part", partAuthority)
	var saveErr error
	switch {
	case errors.Is(failed.err, errAuthorityNotSaved):
		saveErr = failed.err
	case envelope.SourceEventID != "":
		saved, err := in.storeAuthorityEnvelope(ctx, envelope, msg.Subject, attempts,
			in.tuning.headWriteRedeliverAfter, failure, terminal)
		saveErr = err
		if err == nil {
			if len(saved) == 0 {
				return deliverAcknowledge
			}
			attempts = saved[0].Attempts
			if !saved[0].Terminal {
				in.wakeAuthorityRetries()
				log.Info("dispatch delivery: saved a failed access event for retry", "delivery", attempts, "error", failure)
				in.outcomes.count(partAuthority, outcomeKept)
				return deliverAcknowledge
			}
		}
	}
	if ctx.Err() != nil || errors.Is(saveErr, duty.ErrFenced) {
		return deliverHandBack
	}
	if saveErr != nil {
		state := store.ReadSQLState(saveErr)
		log = log.With("save_error", githubapp.ShownErr(saveErr))
		stopped := terminal || state.DataException() || state.IntegrityConstraintViolation()
		recorded, err := in.recordAuthoritySaveFailure(ctx, envelope, msg.Subject, attempts, stopped, failure)
		switch {
		case ctx.Err() != nil || errors.Is(err, duty.ErrFenced):
			return deliverHandBack
		case err != nil:
			log = log.With("retry_record_error", githubapp.ShownErr(err))
			recordState := store.ReadSQLState(err)
			if !stopped && !brokerSpent && !recordState.DataException() && !recordState.IntegrityConstraintViolation() {
				log.Warn(eventHandedBackLine, "delivery", attempts, "error", failure)
				return deliverHandBack
			}
		case len(recorded) == 0:
			return deliverAcknowledge
		case recorded[0].Replay:
			in.reportStoppedAuthority(ctx, envelope.SourceEventID, recorded[0])
			return deliverAcknowledge
		default:
			attempts = recorded[0].Attempts
			if !recorded[0].Terminal {
				log.Warn(eventHandedBackLine, "delivery", attempts, "error", failure)
				return deliverHandBack
			}
		}
	}
	if saveErr != nil || envelope.SourceEventID == "" {
		log = log.With("payload", envelope.Payload, "issued_at", envelope.IssuedAt)
	}
	log.Error(eventGivenUpLine, "delivery", attempts, "error", failure)
	in.outcomes.count(partAuthority, outcomeGaveUp)
	return deliverGiveUp
}

func (in *Intake) recordAuthoritySaveFailure(ctx context.Context, envelope *listenerwire.Envelope, subject string,
	attempts int64, terminal bool, failure string,
) ([]authorityWrite, error) {
	saving, cancel := context.WithTimeout(ctx, in.tuning.messageTimeout)
	defer cancel()
	return duty.CollectFenced(saving, in.pool, pgx.RowToStructByPos[authorityWrite], `
		with applied as (
			select from applied_deliveries where delivery_id = $1 and effect = $6
		), recorded as (
			insert into delivery_authority_retry_attempts as retry (delivery_guid, attempts, terminal, last_error, subject, payload, issued_at)
			select $1, $2::bigint, $3::boolean or $2 >= $4::bigint, $5, $7, $8, $9
			where not exists (select from applied)
			on conflict (delivery_guid) do update set
				attempts = greatest(retry.attempts + 1, excluded.attempts),
				terminal = $3 or greatest(retry.attempts + 1, excluded.attempts) >= $4,
				last_error = excluded.last_error
			where not retry.terminal
			returning attempts, terminal
		)
		select attempts, terminal, false, '', '', 0::bigint, '' from recorded
		union all
		select attempts, terminal, true, subject, payload, issued_at, last_error
		from delivery_authority_retry_attempts where delivery_guid = $1 and terminal
			and not exists (select from applied) and not exists (select from recorded)`,
		envelope.SourceEventID, attempts, terminal, int64(in.tuning.headWriteMaxDeliveries),
		failure, effectGitHubAuthority, subject, envelope.Payload, envelope.IssuedAt)
}

func (in *Intake) saveAuthorityEnvelope(ctx context.Context, envelope *listenerwire.Envelope, subject string,
	attempts int64, delay time.Duration, failure string, terminal bool,
) (bool, error) {
	saved, err := in.storeAuthorityEnvelope(ctx, envelope, subject, attempts, delay, failure, terminal)
	return len(saved) != 0, err
}

func (in *Intake) storeAuthorityEnvelope(ctx context.Context, envelope *listenerwire.Envelope, subject string,
	attempts int64, delay time.Duration, failure string, terminal bool,
) ([]authorityWrite, error) {
	var fields struct{ Kind, Action string }
	_ = json.Unmarshal([]byte(envelope.Payload), &fields)
	saving, cancel := context.WithTimeout(ctx, in.tuning.messageTimeout)
	defer cancel()
	saved, err := duty.CollectFenced(saving, in.pool, pgx.RowToStructByPos[authorityWrite], `with `+authorityMarker+`,
		`+stoppedAuthority+`,
		applied as (
			select from applied_deliveries where delivery_id = $1 and effect = $11
		), budget as (
			select greatest($7::bigint,
				coalesce(f.attempts + ($7 > 0)::integer, 0)) as attempts,
				coalesce(nullif($6::text, ''), f.last_error, '') as last_error,
				f.attempts as transferred_attempts
			from (values ($1::text)) incoming(delivery_guid)
			left join fallback f using (delivery_guid)
			where not exists (select from stopped) and not exists (select from applied)
		), saved as (
			insert into delivery_owed_envelopes as owed (delivery_guid, subject, payload, kind, action, last_error,
				attempts, next_attempt_at, received_at)
			select $1, $2, $3, $4, $5, last_error, attempts,
				case when $8::boolean or attempts >= $13::bigint then 'infinity'
					else now() + $9::bigint * interval '1 microsecond' end,
				coalesce($10::timestamptz, now())
			from budget
			on conflict (delivery_guid) do update set
				attempts = excluded.attempts,
				last_error = excluded.last_error,
				next_attempt_at = excluded.next_attempt_at
			where owed.next_attempt_at < 'infinity' and excluded.attempts > owed.attempts
				and (owed.attempts = 0 or (select transferred_attempts is not null from budget))
			returning delivery_guid, attempts, next_attempt_at
		), cleared as (
			delete from delivery_authority_retry_attempts f using saved, budget
			where f.delivery_guid = saved.delivery_guid and not f.terminal
				and f.attempts = budget.transferred_attempts
		)
		select attempts, next_attempt_at = 'infinity', false, '', '', 0::bigint, '' from saved
		cross join lateral (select pg_notify($12, '') where saved.delivery_guid = $1) as notified
		union all
		select attempts, true, true, subject, payload, issued_at, last_error
		from stopped where not exists (select from applied)`,
		envelope.SourceEventID, subject, envelope.Payload, fields.Kind, fields.Action, failure, attempts, terminal,
		delay.Microseconds(), nullableEnvelopeTime(envelope), effectGitHubAuthority, AuthorityRetryChannel,
		int64(in.tuning.headWriteMaxDeliveries))
	if err != nil || len(saved) == 0 {
		return nil, err
	}
	if saved[0].Replay {
		in.reportStoppedAuthority(ctx, envelope.SourceEventID, saved[0])
		return nil, nil
	}
	return saved, nil
}

func (in *Intake) wakeAuthorityRetries() {
	select {
	case in.authoritySaved <- struct{}{}:
	default:
	}
}

func nullableEnvelopeTime(envelope *listenerwire.Envelope) *time.Time {
	received := envelopeReceivedAt(envelope)
	if received.IsZero() {
		return nil
	}
	return &received
}

func (in *Intake) startAuthorityRetries(ctx context.Context) {
	in.mu.Lock()
	binding := in.delivering
	in.mu.Unlock()
	if binding == nil || binding.hold == nil {
		return
	}
	working, cancel := untilLost(binding.handling, binding.hold)
	stop := context.AfterFunc(ctx, cancel)
	in.authorityRetries.Go(func() {
		defer stop()
		defer cancel()
		in.runAuthorityRetries(store.WithBackgroundPass(working))
	})
}

func (in *Intake) runSavedAuthority(ctx context.Context) {
	in.authorityRetries.Go(func() { in.runAuthorityRetries(store.WithBackgroundPass(ctx)) })
}

func (in *Intake) runAuthorityRetries(ctx context.Context) {
	for ctx.Err() == nil {
		wait, err := in.retryNextAuthority(ctx)
		if err != nil && ctx.Err() == nil {
			in.tuning.log.Error("dispatch delivery: retry a saved access event", "error", githubapp.ShownErr(err))
			wait = in.tuning.headWriteRedeliverAfter
		}
		if wait == 0 {
			continue
		}
		var timer clock.Timer
		var due <-chan time.Time
		if wait > 0 {
			timer = in.clock.NewTimer(wait)
			due = timer.C()
		}
		select {
		case <-ctx.Done():
		case <-in.authorityWake:
		case <-in.authoritySaved:
		case <-due:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

type authorityAttempt struct {
	saved, wake bool
}

func (in *Intake) beginAuthorityAttempt(id string, fromSaved bool) (started, alreadySaved bool) {
	in.authorityMu.Lock()
	defer in.authorityMu.Unlock()
	if attempt, busy := in.authorityApplying[id]; busy {
		if fromSaved {
			attempt.wake = true
			in.authorityApplying[id] = attempt
		}
		return false, attempt.saved
	}
	if in.authorityApplying == nil {
		in.authorityApplying = make(map[string]authorityAttempt)
	}
	in.authorityApplying[id] = authorityAttempt{saved: fromSaved}
	return true, false
}

func (in *Intake) endAuthorityAttempt(id string) {
	in.authorityMu.Lock()
	wake := in.authorityApplying[id].wake
	delete(in.authorityApplying, id)
	in.authorityMu.Unlock()
	if wake {
		in.wakeAuthorityRetries()
	}
}

type owedAuthority struct {
	id, subject, payload, lastError string
	attempts                        int64
	received                        time.Time
}

func (in *Intake) retryNextAuthority(working context.Context) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(working, in.tuning.messageTimeout)
	defer cancel()
	var saved owedAuthority
	var seconds float64
	var applied bool
	err := in.pool.QueryRow(ctx, `
		select o.delivery_guid, o.subject, o.payload, coalesce(o.last_error, ''), o.attempts, o.received_at,
		       extract(epoch from o.next_attempt_at - clock_timestamp())::double precision,
		       a.delivery_id is not null
		from delivery_owed_envelopes o
		left join applied_deliveries a on a.delivery_id = o.delivery_guid and a.effect = $2
		where o.kind = any($1) and o.next_attempt_at < 'infinity'
			and left(lower(o.subject), char_length($8::text)) = $8
			and (a.delivery_id is not null or (
				not exists (select from delivery_authority_retry_attempts f where f.delivery_guid = o.delivery_guid and f.terminal)
				and ($3 or o.kind in ($4, $5)
					or (o.kind = $6 and o.action in ('deleted', 'suspend'))
					or (o.kind = $7 and o.action = 'removed'))))
		order by o.next_attempt_at, o.owed_since, o.delivery_guid limit 1`,
		authorityRetryKinds, effectGitHubAuthority, in.canMarkGrant(),
		githubauthorityevents.KindRepository, githubauthorityevents.KindAuthorization,
		githubauthorityevents.KindInstallation, githubauthorityevents.KindInstallationRepositories, in.tuning.repositorySubjectPrefix()).
		Scan(&saved.id, &saved.subject, &saved.payload, &saved.lastError, &saved.attempts, &saved.received, &seconds, &applied)
	if errors.Is(err, pgx.ErrNoRows) {
		return -1, nil
	}
	if err != nil {
		return 0, err
	}
	if wait := time.Duration(seconds * float64(time.Second)); wait > 0 {
		return wait, nil
	}
	if applied {
		return 0, in.clearAuthorityRetry(ctx, saved)
	}
	limit := int64(in.tuning.headWriteMaxDeliveries)
	if saved.attempts >= limit {
		return 0, in.endAuthorityRetry(ctx, saved, saved.lastError)
	}
	if started, _ := in.beginAuthorityAttempt(saved.id, true); !started {
		return -1, nil
	}
	defer in.endAuthorityAttempt(saved.id)

	type reservation struct {
		Attempts  int64
		Exhausted bool
		LastError string
	}
	claimed, err := duty.CollectFenced(ctx, in.pool, pgx.RowToStructByPos[reservation], `
		with fallback as (
			select attempts, terminal, last_error from delivery_authority_retry_attempts
			where delivery_guid = $1 for update
		), budget as (
			select greatest($2::bigint, coalesce((select attempts from fallback), 0)) as attempts,
				(select last_error from fallback where attempts > $2) as last_error
			where not coalesce((select terminal from fallback), false)
		), reserved as (
			update delivery_owed_envelopes o set
				attempts = budget.attempts + (budget.attempts < $4::bigint)::integer,
				last_error = coalesce(budget.last_error, o.last_error),
				next_attempt_at = clock_timestamp() + $3::bigint * interval '1 microsecond'
			from budget
			where o.delivery_guid = $1 and o.attempts = $2 and o.next_attempt_at <= clock_timestamp()
			returning o.delivery_guid, o.attempts, budget.attempts >= $4 as exhausted, coalesce(o.last_error, '') as last_error
		), cleared as (
			delete from delivery_authority_retry_attempts f using reserved, fallback
			where f.delivery_guid = reserved.delivery_guid and not f.terminal and f.attempts = fallback.attempts
		)
		select attempts, exhausted, last_error from reserved`, saved.id, saved.attempts,
		in.tuning.headWriteRedeliverAfter.Microseconds(), limit)
	if err != nil || len(claimed) == 0 {
		return 0, err
	}
	saved.attempts = claimed[0].Attempts
	saved.lastError = claimed[0].LastError
	if claimed[0].Exhausted {
		return 0, in.endAuthorityRetry(ctx, saved, saved.lastError)
	}
	original := &listenerwire.Envelope{Source: "github", SourceEventID: saved.id, Topic: saved.subject, Payload: saved.payload}
	var fields map[string]json.RawMessage
	var repo string
	if err = json.Unmarshal([]byte(saved.payload), &fields); err != nil {
		err = fmt.Errorf("%w: %w", errMalformedPayload, err)
	} else {
		_ = json.Unmarshal(fields["repo"], &repo)
		handling := context.WithValue(withReceivedAt(withDeliveryID(ctx, saved.id), saved.received), authorityRetryKey{}, true)
		err = in.applyGitHubAuthority(handling, original, repo)
	}
	finished, end := context.WithTimeout(working, in.tuning.messageTimeout)
	defer end()
	if err == nil {
		return 0, in.clearAuthorityRetry(finished, saved)
	}
	failure := githubapp.ShownErr(err).Error()
	if fateOf(partFailure{partAuthority, err}, saved.attempts >= limit) == giveUp {
		return 0, in.endAuthorityRetry(finished, saved, failure)
	}
	_, err = duty.ExecFenced(finished, in.pool, `
		update delivery_owed_envelopes set last_error = $3 where delivery_guid = $1 and attempts = $2`,
		saved.id, saved.attempts, failure)
	return 0, err
}

const clearAppliedAuthorityRetry = `with applied as (
	select from applied_deliveries where delivery_id = $1 and effect = $3
), cleared_marker as (
	delete from delivery_authority_retry_attempts where delivery_guid = $1 and exists (select from applied)
	returning delivery_guid
), cleared as (
	delete from delivery_owed_envelopes
	where delivery_guid = coalesce((select delivery_guid from cleared_marker), $1::text)
		and attempts = $2 and exists (select from applied)
	returning delivery_guid
)`

func (in *Intake) clearAuthorityRetry(ctx context.Context, saved owedAuthority) error {
	_, err := duty.ExecFenced(ctx, in.pool, clearAppliedAuthorityRetry+` select delivery_guid from cleared`,
		saved.id, saved.attempts, effectGitHubAuthority)
	return err
}

func (in *Intake) endAuthorityRetry(ctx context.Context, saved owedAuthority, failure string) error {
	if failure == "" {
		failure = "the reserved attempt ended without recording its result"
	}
	ended, err := duty.ExecFenced(ctx, in.pool, clearAppliedAuthorityRetry+`
		update delivery_owed_envelopes set next_attempt_at = 'infinity', last_error = $4
		where delivery_guid = $1 and attempts = $2 and next_attempt_at < 'infinity'
			and not exists (select from applied)`, saved.id, saved.attempts, effectGitHubAuthority, failure)
	if err != nil {
		return fmt.Errorf("record the stopped access event %q: %w", saved.id, err)
	}
	if ended.RowsAffected() != 0 {
		in.tuning.log.Error(eventGivenUpLine, "delivery_guid", saved.id, "subject", saved.subject,
			"part", partAuthority, "delivery", saved.attempts, "error", failure)
		in.outcomes.count(partAuthority, outcomeGaveUp)
	}
	return nil
}
