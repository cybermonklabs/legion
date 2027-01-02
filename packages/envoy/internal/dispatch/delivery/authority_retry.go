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

func claimAuthorityEffect(ctx context.Context, tx pgx.Tx) (bool, error) {
	if ctx.Value(authorityRetryKey{}) != nil {
		return claimEffect(ctx, tx, effectGitHubAuthority)
	}
	tag, err := tx.Exec(ctx, `
		insert into applied_deliveries (delivery_id, effect)
		select $1, $2 where not exists (select from delivery_owed_envelopes where delivery_guid = $1)
		on conflict (delivery_id, effect) do nothing`, deliveryIDOf(ctx), effectGitHubAuthority)
	return tag.RowsAffected() != 0, err
}

func (in *Intake) settleAuthority(ctx context.Context, msg *natsgo.Msg, envelope *listenerwire.Envelope, failed partFailure) deliverEnd {
	if ctx.Err() != nil {
		return deliverHandBack
	}
	delivered, spent := headWriteDeliveriesSpent(in.tuning.log, msg, in.tuning.headWriteMaxDeliveries)
	terminal := fateOf(failed, spent) == giveUp
	failure := githubapp.ShownErr(failed.err).Error()
	log := in.tuning.log.With("delivery_guid", envelope.SourceEventID, "subject", msg.Subject,
		"stream_seq", streamSeqOf(ctx), "part", partAuthority, "delivery", delivered)
	var saveErr error
	switch {
	case errors.Is(failed.err, errGrantNotSaved):
		saveErr = failed.err
	case in.sharedAuthority:
		if !terminal {
			log.Warn(eventHandedBackLine, "error", failure)
			return deliverHandBack
		}
	case envelope.SourceEventID != "":
		added, err := in.saveAuthorityEnvelope(ctx, envelope, msg.Subject, max(1, int64(delivered)),
			in.tuning.headWriteRedeliverAfter, failure, terminal)
		saveErr = err
		if err == nil && !added {
			return deliverAcknowledge
		}
		if err == nil && !terminal {
			in.wakeAuthorityRetries()
			log.Info("dispatch delivery: saved a failed access event for retry", "error", failure)
			in.outcomes.count(partAuthority, outcomeKept)
			return deliverAcknowledge
		}
	}
	if ctx.Err() != nil {
		return deliverHandBack
	}
	if saveErr != nil {
		state := store.ReadSQLState(saveErr)
		log = log.With("save_error", githubapp.ShownErr(saveErr))
		if !spent && !state.DataException() && !state.IntegrityConstraintViolation() {
			log.Warn(eventHandedBackLine, "error", failure)
			return deliverHandBack
		}
	}
	if in.sharedAuthority || saveErr != nil || envelope.SourceEventID == "" {
		log = log.With("payload", envelope.Payload, "issued_at", envelope.IssuedAt)
	}
	log.Error(eventGivenUpLine, "error", failure)
	in.outcomes.count(partAuthority, outcomeGaveUp)
	return deliverGiveUp
}

func (in *Intake) saveAuthorityEnvelope(ctx context.Context, envelope *listenerwire.Envelope, subject string,
	attempts int64, delay time.Duration, failure string, terminal bool,
) (bool, error) {
	var fields struct{ Kind, Action string }
	_ = json.Unmarshal([]byte(envelope.Payload), &fields)
	saving, cancel := context.WithTimeout(ctx, in.tuning.messageTimeout)
	defer cancel()
	added, err := duty.ExecFenced(saving, in.pool, `
		with saved as (
			insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action, last_error,
				attempts, next_attempt_at, received_at)
			select $1, $2, $3, $4, $5, $6, $7,
				case when $8 then 'infinity' else now() + $9::bigint * interval '1 microsecond' end,
				coalesce($10::timestamptz, now())
			where not exists (select from applied_deliveries where delivery_id = $1 and effect = $11)
			on conflict (delivery_guid) do nothing returning 1
		)
		select pg_notify($12, '') from saved`, envelope.SourceEventID, subject,
		envelope.Payload, fields.Kind, fields.Action, failure, attempts, terminal,
		delay.Microseconds(), nullableEnvelopeTime(envelope), effectGitHubAuthority, AuthorityRetryChannel)
	return added.RowsAffected() != 0, err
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
		       exists (select from applied_deliveries where delivery_id = o.delivery_guid and effect = $2)
		from delivery_owed_envelopes o
		where o.kind = any($1) and o.next_attempt_at < 'infinity'
			and ($3 or o.kind in ($4, $5)
				or (o.kind = $6 and o.action in ('deleted', 'suspend'))
				or (o.kind = $7 and o.action = 'removed'))
		order by o.next_attempt_at, o.owed_since, o.delivery_guid limit 1`,
		authorityRetryKinds, effectGitHubAuthority, in.canMarkGrant(),
		githubauthorityevents.KindRepository, githubauthorityevents.KindAuthorization,
		githubauthorityevents.KindInstallation, githubauthorityevents.KindInstallationRepositories).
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

	claimed, err := duty.ExecFenced(ctx, in.pool, `
		update delivery_owed_envelopes set attempts = attempts + 1,
			next_attempt_at = clock_timestamp() + $3::bigint * interval '1 microsecond'
		where delivery_guid = $1 and attempts = $2 and next_attempt_at <= clock_timestamp()`,
		saved.id, saved.attempts, in.tuning.headWriteRedeliverAfter.Microseconds())
	if err != nil || claimed.RowsAffected() == 0 {
		return 0, err
	}
	saved.attempts++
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

func (in *Intake) clearAuthorityRetry(ctx context.Context, saved owedAuthority) error {
	_, err := duty.ExecFenced(ctx, in.pool, `delete from delivery_owed_envelopes where delivery_guid = $1 and attempts = $2`,
		saved.id, saved.attempts)
	return err
}

func (in *Intake) endAuthorityRetry(ctx context.Context, saved owedAuthority, failure string) error {
	if failure == "" {
		failure = "the reserved attempt ended without recording its result"
	}
	ended, err := duty.ExecFenced(ctx, in.pool, `
		with applied as (
			select from applied_deliveries where delivery_id = $1 and effect = $4
		), cleared as (
			delete from delivery_owed_envelopes where delivery_guid = $1 and attempts = $2
				and exists (select from applied)
		)
		update delivery_owed_envelopes set next_attempt_at = 'infinity', last_error = $3
		where delivery_guid = $1 and attempts = $2 and next_attempt_at < 'infinity'
			and not exists (select from applied)`, saved.id, saved.attempts, failure, effectGitHubAuthority)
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
