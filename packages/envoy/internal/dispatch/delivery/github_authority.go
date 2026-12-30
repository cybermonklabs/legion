package delivery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var errGitHubAuthorityNotApplied = errors.New("the authority a GitHub event ends was not stored")

var gitHubAuthorityActor = model.Actor{Kind: "system", ID: "github-events"}

func (in *Intake) applyGitHubAuthority(ctx context.Context, envelope *contracts.Envelope) error {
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
	var observation *store.GitHubRepositoryObservation
	switch event.Kind {
	case contracts.GitHubAuthorityKindRepository:
		if event.Repository != "" {
			change.Repositories = append(change.Repositories, strings.ToLower(event.Repository))
		}
		if event.PreviousRepository != "" && !strings.EqualFold(event.Repository, event.PreviousRepository) {
			change.Repositories = append(change.Repositories, strings.ToLower(event.PreviousRepository))
		}
		if (event.Action == "renamed" || event.Action == "transferred") &&
			event.Repository != "" && event.PreviousRepository != "" && envelope.IssuedAt > 0 {
			observation = &store.GitHubRepositoryObservation{
				Source: store.GitHubRepositoryObservationDelivery, SourceKey: event.Delivery,
				RepositoryID: event.RepositoryIDs[0], Repository: event.Repository,
				PreviousRepository: event.PreviousRepository, Action: event.Action,
				ObservedAt: time.UnixMilli(envelope.IssuedAt),
			}
		}
	case contracts.GitHubAuthorityKindAuthorization:
		if event.Action == "revoked" {
			change.GitHubUserID = event.GitHubUserID
		}
	}
	applied, ended, err := in.endGitHubAuthority(ctx, change, observation)
	if err != nil {
		return fmt.Errorf("%w: delivery %s (%s %s): %w", errGitHubAuthorityNotApplied, event.Delivery, event.Kind, event.Action, err)
	}
	if !applied {
		in.tuning.log.Info("dispatch delivery: a GitHub authority event's delivery was applied before; it ends nothing again",
			"delivery_guid", event.Delivery, "kind", event.Kind, "action", event.Action)
		return nil
	}
	in.tuning.log.Info("dispatch delivery: applied a GitHub authority event",
		"delivery_guid", event.Delivery, "kind", event.Kind, "action", event.Action, "repository_ids", event.RepositoryIDs,
		"every_repository", event.EveryRepository, "installation_id", event.InstallationID, "github_user_id", event.GitHubUserID,
		"generations_moved", ended.Repositories, "connections_ended", ended.Connections)
	return nil
}

func (in *Intake) endGitHubAuthority(ctx context.Context, change store.GitHubAuthorityChange, observation *store.GitHubRepositoryObservation) (bool, store.GitHubAuthorityEnded, error) {
	var ended store.GitHubAuthorityEnded
	tx, err := duty.BeginFenced(ctx, in.pool, pgx.TxOptions{})
	if err != nil {
		return false, ended, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if observation != nil {
		if _, err := store.RecordGitHubRepositoryObservation(ctx, tx, *observation); err != nil {
			return false, ended, err
		}
	}
	claimed, err := claimEffect(ctx, tx, effectGitHubAuthority)
	if err != nil {
		return false, ended, err
	}
	if !claimed {
		return false, ended, tx.Commit(ctx)
	}
	if ended, err = store.EndGitHubAuthority(ctx, tx, change); err != nil {
		return false, ended, err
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
		event, err := in.events.Append(ctx, tx, model.Event{Type: wireevents.GitHubRepositoryInvalidatedEvent, Actor: gitHubAuthorityActor, Payload: payload})
		if err != nil {
			return false, ended, fmt.Errorf("append %s: %w", wireevents.GitHubRepositoryInvalidatedEvent, err)
		}
		invalidated = append(invalidated, event)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, ended, err
	}
	in.events.Committed(invalidated...)
	return true, ended, nil
}
