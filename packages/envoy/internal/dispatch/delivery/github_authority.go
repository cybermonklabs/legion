package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var errGitHubAuthorityNotApplied = errors.New("the authority a GitHub event ends was not stored")

type gitHubRevocationCutoffError struct {
	userID int64
	err    error
}

func (e *gitHubRevocationCutoffError) Error() string {
	return "read the parked revocation's cutoff: " + e.err.Error()
}

func (e *gitHubRevocationCutoffError) Unwrap() error { return e.err }

var gitHubAuthorityActor = model.Actor{Kind: "system", ID: "github-events"}

const (
	owedReadMost  = 3 * time.Second
	owedWriteMost = 3 * time.Second
)

func owedReadWithin(messageTimeout time.Duration) time.Duration {
	return min(messageTimeout/10, owedReadMost)
}

func (in *Intake) applyGitHubAuthority(ctx context.Context, envelope *contracts.Envelope, repo string) error {
	return applyGitHubAuthority(ctx, in.pool, in.events, in.tuning.log, envelope, repo, owedReadWithin(in.tuning.messageTimeout))
}

func applyGitHubAuthority(ctx context.Context, pool *store.Pool, broker *events.Broker, log *slog.Logger, envelope *contracts.Envelope, repo string, cutoffTimeout time.Duration) error {
	event, ok, err := contracts.DecodeGitHubAuthorityEvent(*envelope)
	if err != nil {
		return fmt.Errorf("%w: %w", errMalformedPayload, err)
	}
	if !ok {
		return nil
	}
	if deliveryIDOf(ctx) == "" {
		return fmt.Errorf("%w: a %s event names no delivery", errMalformedPayload, event.Kind)
	}
	change := store.GitHubAuthorityChange{RepositoryIDs: event.RepositoryIDs, EveryRepository: event.EveryRepository}
	switch event.Kind {
	case contracts.GitHubAuthorityKindRepository:
		if repo != "" {
			change.Repositories = []string{strings.ToLower(repo)}
		}
	case contracts.GitHubAuthorityKindAuthorization:
		if event.Action == "revoked" {
			change.GitHubUserID = event.GitHubUserID
		}
	}
	applied, ended, err := endGitHubAuthority(ctx, pool, broker, change, cutoffTimeout)
	if err != nil {
		return fmt.Errorf("%w: delivery %s (%s %s): %w", errGitHubAuthorityNotApplied, event.Delivery, event.Kind, event.Action, err)
	}
	if !applied {
		log.Info("dispatch delivery: a GitHub authority event's delivery was applied before; it ends nothing again",
			"delivery_guid", event.Delivery, "kind", event.Kind, "action", event.Action)
		return nil
	}
	log.Info("dispatch delivery: applied a GitHub authority event",
		"delivery_guid", event.Delivery, "kind", event.Kind, "action", event.Action, "repository_ids", event.RepositoryIDs,
		"every_repository", event.EveryRepository, "installation_id", event.InstallationID, "github_user_id", event.GitHubUserID,
		"generations_moved", ended.Repositories, "connections_ended", ended.Connections)
	return nil
}

func endGitHubAuthority(ctx context.Context, pool *store.Pool, broker *events.Broker, change store.GitHubAuthorityChange, cutoffTimeout time.Duration) (bool, store.GitHubAuthorityEnded, error) {
	var ended store.GitHubAuthorityEnded
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, ended, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	guid := deliveryIDOf(ctx)
	if err := lockAuthorityDelivery(ctx, tx, guid); err != nil {
		return false, ended, err
	}
	claimed, err := claimEffect(ctx, tx, effectGitHubAuthority)
	if err != nil {
		return false, ended, err
	}
	if !claimed {
		if change.GitHubUserID == 0 {
			return false, ended, nil
		}
		if err := store.ClearPendingGitHubRevocation(ctx, tx, guid); err != nil {
			return false, ended, fmt.Errorf("clear the applied revocation's gate: %w", err)
		}
		return false, ended, tx.Commit(ctx)
	}
	if change.GitHubUserID > 0 {
		read, cancel := context.WithTimeout(ctx, cutoffTimeout)
		change.ConnectionsWrittenBy, err = owedSince(read, tx, guid)
		cancel()
		if err != nil {
			return false, ended, &gitHubRevocationCutoffError{userID: change.GitHubUserID, err: err}
		}
	}
	if ended, err = store.EndGitHubAuthority(ctx, tx, change); err != nil {
		return false, ended, err
	}
	if change.GitHubUserID > 0 {
		if err := store.ClearPendingGitHubRevocation(ctx, tx, guid); err != nil {
			return false, ended, fmt.Errorf("clear the revocation's gate: %w", err)
		}
	}
	var invalidated []model.Event
	if len(change.RepositoryIDs) > 0 || change.EveryRepository {
		payload := wireevents.GitHubRepositoryInvalidatedEventPayload{RepositoryIDs: []string{}, EveryRepository: change.EveryRepository}
		if !change.EveryRepository {
			payload.RepositoryIDs = make([]string, 0, len(change.RepositoryIDs))
			for _, id := range change.RepositoryIDs {
				payload.RepositoryIDs = append(payload.RepositoryIDs, strconv.FormatInt(id, 10))
			}
		}
		event, err := broker.Append(ctx, tx, model.Event{Type: wireevents.GitHubRepositoryInvalidatedEvent, Actor: gitHubAuthorityActor, Payload: payload})
		if err != nil {
			return false, ended, fmt.Errorf("append %s: %w", wireevents.GitHubRepositoryInvalidatedEvent, err)
		}
		invalidated = append(invalidated, event)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, ended, err
	}
	broker.Committed(invalidated...)
	return true, ended, nil
}

func lockAuthorityDelivery(ctx context.Context, tx pgx.Tx, guid string) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended('github-authority-delivery:' || $1, 0))`, guid)
}

func (in *Intake) parkGitHubAuthority(ctx context.Context, envelope *contracts.Envelope, subject string, cause error) (saved, settled bool, err error) {
	event, ok, err := contracts.DecodeGitHubAuthorityEvent(*envelope)
	if err != nil {
		return false, false, err
	}
	guid, received := envelope.SourceEventID, envelopeReceivedAt(envelope)
	settled, err = in.writeUnsettledGitHubAuthority(ctx, guid, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := saveOwedEnvelope(ctx, tx, guid, subject, envelope.Payload, cause.Error(), received)
		if err != nil {
			return err
		}
		saved = stored
		if ok && event.Kind == contracts.GitHubAuthorityKindAuthorization && event.Action == "revoked" {
			var cutoff *gitHubRevocationCutoffError
			return store.RecordPendingGitHubRevocation(ctx, tx, guid, event.GitHubUserID, received, !errors.As(cause, &cutoff))
		}
		return nil
	})
	return saved && err == nil, settled, err
}

func (in *Intake) keepPendingGitHubRevocation(ctx context.Context, envelope *contracts.Envelope, userID int64) (bool, error) {
	return in.writeUnsettledGitHubAuthority(ctx, envelope.SourceEventID, func(ctx context.Context, tx pgx.Tx) error {
		return store.RecordPendingGitHubRevocation(ctx, tx, envelope.SourceEventID, userID, envelopeReceivedAt(envelope), false)
	})
}

func (in *Intake) writeUnsettledGitHubAuthority(ctx context.Context, guid string, write func(context.Context, pgx.Tx) error) (settled bool, err error) {
	ctx, cancel := in.tuning.clock.WithTimeout(withDeliveryID(ctx, guid), min(in.tuning.messageTimeout, owedWriteMost))
	defer cancel()
	tx, err := duty.BeginFenced(ctx, in.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := lockAuthorityDelivery(ctx, tx, guid); err != nil {
		return false, err
	}
	settled, err = effectClaimed(ctx, tx, effectGitHubAuthority)
	if err != nil || settled {
		return settled, err
	}
	if err := write(ctx, tx); err != nil {
		return false, err
	}
	return false, tx.Commit(ctx)
}
