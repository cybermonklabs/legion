package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	signedLaunchRecoveryBatch = 100
	signedLaunchRecoveryRead  = 5 * time.Second
)

type signedLaunchCursor struct {
	mu     sync.Mutex
	recent time.Time
	older  bool
	after  PullRequestKey
}

func (in *Intake) recoverSignedLaunchObservations(ctx context.Context) error {
	cursor := &in.signedLaunchRecovery
	cursor.mu.Lock()
	defer cursor.mu.Unlock()
	read, cancel := context.WithTimeout(ctx, signedLaunchRecoveryRead)
	stream, err := in.nats.CIStreamInfo(read, bus.Stream)
	cancel()
	if err != nil {
		return err
	}
	if stream.FirstSeq == 0 || stream.FirstSeq > stream.LastSeq {
		return nil
	}
	if cursor.recent.IsZero() {
		cursor.recent = in.readTime().Add(-contracts.DeliveryDuplicateWindow)
	}
	visit := func(ctx context.Context, head PullRequestHead) error {
		return in.recoverSignedLaunchObservation(ctx, stream, head)
	}
	if !cursor.older {
		if err := in.recoverSignedLaunchHeads(ctx, cursor, visit); err != nil {
			return err
		}
		cursor.older, cursor.after = true, PullRequestKey{}
	}
	if err := in.recoverSignedLaunchHeads(ctx, cursor, visit); err != nil {
		return err
	}
	cursor.recent, cursor.older, cursor.after = time.Time{}, false, PullRequestKey{}
	return nil
}

func (in *Intake) recoverSignedLaunchHeads(ctx context.Context, cursor *signedLaunchCursor, visit func(context.Context, PullRequestHead) error) error {
	for {
		heads, err := in.signedLaunchHeads(ctx, cursor)
		if err != nil {
			return err
		}
		for _, head := range heads {
			if err := ctx.Err(); err != nil {
				return err
			}
			read, cancel := context.WithTimeout(ctx, signedLaunchRecoveryRead)
			err := visit(read, head)
			cancel()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				in.tuning.log.Warn("dispatch delivery: recover the signed launch observation", "repo", head.Repo, "pull", head.Number, "error", err)
			}
			cursor.after = PullRequestKey{Repo: head.Repo, Number: head.Number}
		}
		if len(heads) < signedLaunchRecoveryBatch {
			return nil
		}
	}
}

func (in *Intake) signedLaunchHeads(ctx context.Context, cursor *signedLaunchCursor) ([]PullRequestHead, error) {
	read, cancel := context.WithTimeout(ctx, signedLaunchRecoveryRead)
	defer cancel()
	rows, err := in.pool.Query(read, `
		select h.repo, h.number, h.pull_repository_id, h.pull_request_id, h.head_sha, h.head_ref, h.base_ref, h.event_at, h.state, h.url
		from pull_request_heads h
		where h.state in ('open', 'merged') and isfinite(h.event_at)
		  and `+store.RecordedPullRequestLaunchFacts+` is distinct from `+store.PullRequestLaunchFacts+`
		  and h.pull_repository_id > 0 and h.pull_request_id > 0 and h.head_sha <> '' and h.head_ref <> '' and h.base_ref <> ''
		  and (h.event_at < $1::timestamptz) = $2
		  and ($3 = '' or lower(h.repo) = lower($3)) and (h.repo, h.number) > ($4, $5)
		order by h.repo, h.number limit $6`, cursor.recent, cursor.older, in.tuning.repository,
		cursor.after.Repo, cursor.after.Number, signedLaunchRecoveryBatch)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PullRequestHead, error) {
		var h PullRequestHead
		err := row.Scan(&h.Repo, &h.Number, &h.PullRepositoryID, &h.PullRequestID, &h.HeadSHA, &h.HeadRef, &h.BaseRef, &h.EventAt, &h.State, &h.URL)
		return h, err
	})
}

func signedLaunchSubjects(head PullRequestHead) ([]string, error) {
	owner, repo, err := refs.SplitGitHubRepo(head.Repo)
	if err != nil {
		return nil, err
	}
	number := strconv.Itoa(head.Number)
	subjects := []string{contracts.GithubResourceSubject(owner, repo, "pr", number)}
	if parts := pullRequestLink.FindStringSubmatch(head.URL); parts != nil && parts[3] == number &&
		strings.EqualFold(parts[1]+"/"+parts[2], head.Repo) {
		canonical := contracts.GithubResourceSubject(parts[1], parts[2], "pr", number)
		if canonical != subjects[0] {
			subjects = append(subjects, canonical)
		}
	}
	return subjects, nil
}

func (in *Intake) recoverSignedLaunchObservation(ctx context.Context, stream bus.NotificationStreamState, head PullRequestHead) error {
	subjects, err := signedLaunchSubjects(head)
	if err != nil {
		return err
	}
	var deliveries []signedLaunchDelivery
	for _, subject := range subjects {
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
			if delivery, ok := signedLaunchDeliveryOf(message, head); ok {
				deliveries = append(deliveries, delivery)
			}
			from = message.Sequence + 1
		}
	}
	if len(deliveries) == 0 {
		return nil
	}
	slices.SortFunc(deliveries, func(a, b signedLaunchDelivery) int {
		if order := a.at.Compare(b.at); order != 0 {
			return order
		}
		return cmp.Compare(a.sequence, b.sequence)
	})
	ids := make([]string, len(deliveries))
	matches := make([]bool, len(deliveries))
	for i, delivery := range deliveries {
		ids[i] = delivery.id
		matches[i] = delivery.matches
	}
	return duty.WriteFenced(ctx, in.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := lockObservedPullHead(ctx, tx, head); err != nil {
			return err
		}
		var position int
		err := tx.QueryRow(ctx, `
			select candidate.position
			from unnest($1::text[], $2::boolean[]) with ordinality as candidate(id, matches, position)
			join applied_deliveries a on a.delivery_id = candidate.id and a.effect in ($3, $4)
			join pull_request_heads h on h.repo = $5 and h.number = $6
			where (a.pull_launch_receipt_order > coalesce(h.signed_launch_facts_order, 0) and candidate.matches)
				or (a.pull_launch_receipt_order is null and h.signed_launch_facts_order is null and not exists (
					select from pull_request_former_heads f
					where (f.repo, f.number, f.head_sha) = (h.repo, h.number, h.head_sha)
					  and coalesce(f.event_at > h.opened_at, true)))
			order by a.pull_launch_receipt_order desc nulls last, candidate.position desc limit 1`,
			ids, matches, effectPullRequestEvent, effectPullRequestHead, head.Repo, head.Number).Scan(&position)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		observation := deliveries[position-1]
		if !observation.matches {
			return nil
		}
		head.EventAt = &observation.at
		return recordSignedLaunchObservation(ctx, tx, head)
	})
}

type signedLaunchDelivery struct {
	id       string
	at       time.Time
	sequence uint64
	matches  bool
}

func signedLaunchDeliveryOf(message bus.StoredMessage, head PullRequestHead) (signedLaunchDelivery, bool) {
	envelope, err := decodeEnvelope(message.Data)
	if err != nil || envelope.Source != "github" || envelope.Topic != message.Subject || envelope.SourceEventID == "" ||
		envelope.DedupeKey != "github."+envelope.SourceEventID || (envelope.GithubEvent != "" && envelope.GithubEvent != "pull_request") {
		return signedLaunchDelivery{}, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(envelope.Payload), &fields); err != nil {
		return signedLaunchDelivery{}, false
	}
	payload := flatPayload(fields)
	if payload["kind"] != "pr" || payload["action"] == "" ||
		!strings.EqualFold(payload["repo"], head.Repo) || payload["number"] != strconv.Itoa(head.Number) {
		return signedLaunchDelivery{}, false
	}
	state, stated := envelopeHeadState(payload)
	at := envelopeEventTime(payload["updated_at"], envelopeReceivedAt(&envelope))
	ids := envelopePullIdentity(payload)
	if !stated || at == nil || ids.repositoryID <= 0 || ids.pullID <= 0 ||
		payload["head_sha"] == "" || payload["head_ref"] == "" || payload["base_ref"] == "" {
		return signedLaunchDelivery{}, false
	}
	matches := ids.repositoryID == head.PullRepositoryID && ids.pullID == head.PullRequestID &&
		payload["head_sha"] == head.HeadSHA && payload["head_ref"] == head.HeadRef &&
		payload["base_ref"] == head.BaseRef && state == head.State
	return signedLaunchDelivery{id: envelope.SourceEventID, at: *at, sequence: message.Sequence, matches: matches}, true
}
