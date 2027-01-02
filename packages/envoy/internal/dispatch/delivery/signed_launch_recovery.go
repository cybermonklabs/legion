package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const signedLaunchRecoveryBatch = 100

func (in *Intake) recoverSignedLaunchObservations(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, intakeMessageTimeout)
	defer cancel()
	stream, err := in.nats.CIStreamInfo(ctx, bus.Stream)
	if err != nil {
		return err
	}
	if stream.FirstSeq == 0 || stream.FirstSeq > stream.LastSeq {
		return nil
	}
	recent := in.readTime().Add(-contracts.DeliveryDuplicateWindow)
	if err := in.recoverSignedLaunchHeads(ctx, stream, recent, true); err != nil {
		return err
	}
	return in.recoverSignedLaunchHeads(ctx, stream, recent, false)
}

func (in *Intake) recoverSignedLaunchHeads(ctx context.Context, stream bus.NotificationStreamState, recent time.Time, recentOnly bool) error {
	var after PullRequestKey
	for {
		rows, err := in.pool.Query(ctx, `
			select repo, number, pull_repository_id, pull_request_id, head_sha, head_ref, base_ref, event_at
			from pull_request_heads
			where state = 'open' and signed_launch_observation is null and isfinite(event_at)
			  and pull_repository_id > 0 and pull_request_id > 0 and head_ref <> '' and base_ref <> ''
			  and (event_at >= $1::timestamptz) = $2
			  and ($3 = '' or lower(repo) = lower($3)) and (repo, number) > ($4, $5)
			order by repo, number limit $6`, recent, recentOnly, in.tuning.repository, after.Repo, after.Number, signedLaunchRecoveryBatch)
		if err != nil {
			return err
		}
		heads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PullRequestHead, error) {
			h := PullRequestHead{State: "open"}
			err := row.Scan(&h.Repo, &h.Number, &h.PullRepositoryID, &h.PullRequestID, &h.HeadSHA, &h.HeadRef, &h.BaseRef, &h.EventAt)
			return h, err
		})
		if err != nil {
			return err
		}
		for _, head := range heads {
			if err := in.recoverSignedLaunchObservation(ctx, stream, head); err != nil {
				return fmt.Errorf("recover the signed observation for %s#%d: %w", head.Repo, head.Number, err)
			}
			after = PullRequestKey{Repo: head.Repo, Number: head.Number}
		}
		if len(heads) < signedLaunchRecoveryBatch {
			return nil
		}
	}
}

func (in *Intake) recoverSignedLaunchObservation(ctx context.Context, stream bus.NotificationStreamState, head PullRequestHead) error {
	owner, repo, err := refs.SplitGitHubRepo(head.Repo)
	if err != nil {
		return err
	}
	subject := contracts.GithubResourceSubject(owner, repo, "pr", strconv.Itoa(head.Number))
	var deliveries []string
	for from := stream.FirstSeq; from <= stream.LastSeq; {
		message, err := in.nats.NextStoredMessage(ctx, subject, from)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			break
		}
		if err != nil {
			return err
		}
		if message.Sequence > stream.LastSeq {
			break
		}
		if message.Sequence < from || message.Subject != subject {
			return errors.New("the stored notification does not match its subject and sequence range")
		}
		if delivery := matchingSignedLaunchDelivery(message, head); delivery != "" {
			deliveries = append(deliveries, delivery)
		}
		from = message.Sequence + 1
	}
	if len(deliveries) == 0 {
		return nil
	}
	return duty.WriteFenced(ctx, in.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var delivery string
		err := tx.QueryRow(ctx, `
			select candidate.id from unnest($1::text[]) with ordinality as candidate(id, position)
			where exists (select from applied_deliveries where delivery_id = candidate.id and effect in ($2, $3))
			order by candidate.position desc limit 1`, deliveries, effectPullRequestEvent, effectPullRequestHead).Scan(&delivery)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := lockObservedPullHead(ctx, tx, head); err != nil {
			return err
		}
		return recordSignedLaunchObservation(ctx, tx, head)
	})
}

func matchingSignedLaunchDelivery(message bus.StoredMessage, head PullRequestHead) string {
	envelope, err := decodeEnvelope(message.Data)
	if err != nil || envelope.Source != "github" || envelope.Topic != message.Subject || envelope.SourceEventID == "" ||
		envelope.DedupeKey != "github."+envelope.SourceEventID || (envelope.GithubEvent != "" && envelope.GithubEvent != "pull_request") {
		return ""
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(envelope.Payload), &fields); err != nil {
		return ""
	}
	payload := flatPayload(fields)
	if payload["kind"] != "pr" || payload["action"] == "" || payload["action"] == "closed" || payload["state"] != "open" ||
		payload["merged"] == "true" || !strings.EqualFold(payload["repo"], head.Repo) || payload["number"] != strconv.Itoa(head.Number) {
		return ""
	}
	ids := envelopePullIdentity(payload)
	if ids.repositoryID != head.PullRepositoryID || ids.pullID != head.PullRequestID ||
		payload["head_sha"] != head.HeadSHA || payload["head_ref"] != head.HeadRef || payload["base_ref"] != head.BaseRef {
		return ""
	}
	at := envelopeEventTime(payload["updated_at"], envelopeReceivedAt(&envelope))
	if at == nil || !at.Truncate(time.Microsecond).Equal(*head.EventAt) {
		return ""
	}
	return envelope.SourceEventID
}
