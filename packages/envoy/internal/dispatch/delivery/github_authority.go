package delivery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var errGitHubAuthorityNotApplied = errors.New("the authority a GitHub event ends was not stored")

var gitHubAuthorityActor = model.Actor{Kind: "system", ID: "github-events"}

func (in *Intake) applyGitHubAuthority(ctx context.Context, envelope *contracts.Envelope, repo string) error {
	event, ok, err := contracts.DecodeGitHubAuthorityEvent(*envelope)
	if err != nil {
		return fmt.Errorf("%w: %w", errMalformedPayload, err)
	}
	if !ok {
		return nil
	}
	if event.Grants() {
		in.tuning.log.Info("dispatch delivery: a GitHub authority event grants access; it ends nothing",
			"delivery_guid", event.Delivery, "kind", event.Kind, "action", event.Action, "installation_id", event.InstallationID)
		if in.pushes == nil {
			return nil
		}
		if err := in.pushes.Granted(ctx, event.InstallationID, event.Account); err != nil {
			return fmt.Errorf("%w: delivery %s (%s %s) was not handed to the architecture importer: %w",
				errGitHubAuthorityNotApplied, event.Delivery, event.Kind, event.Action, err)
		}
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
	applied, ended, err := in.endGitHubAuthority(ctx, change)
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
	if in.pushes == nil || event.Kind == contracts.GitHubAuthorityKindAuthorization {
		return nil
	}
	ending := ""
	if event.Kind == contracts.GitHubAuthorityKindRepository {
		ending = repo
	}
	if err := in.pushes.Revoked(ctx, event.InstallationID, event.Account, ending); err != nil {
		in.tuning.log.Warn("dispatch delivery: an end of the App's access was not handed to the architecture importer; the importer's pass a day after each source's last read reads the source",
			"delivery_guid", event.Delivery, "kind", event.Kind, "action", event.Action, "error", err)
	}
	return nil
}

func (in *Intake) endGitHubAuthority(ctx context.Context, change store.GitHubAuthorityChange) (bool, store.GitHubAuthorityEnded, error) {
	var ended store.GitHubAuthorityEnded
	tx, err := in.pool.Begin(ctx)
	if err != nil {
		return false, ended, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	claimed, err := claimEffect(ctx, tx, effectGitHubAuthority)
	if err != nil || !claimed {
		return false, ended, err
	}
	if ended, err = store.EndGitHubAuthority(ctx, tx, change); err != nil {
		return false, ended, err
	}
	if len(change.RepositoryIDs) > 0 || change.EveryRepository {
		payload := model.GitHubRepositoryInvalidatedEventPayload{RepositoryIDs: []string{}, EveryRepository: change.EveryRepository}
		if !change.EveryRepository {
			payload.RepositoryIDs = make([]string, 0, len(change.RepositoryIDs))
			for _, id := range change.RepositoryIDs {
				payload.RepositoryIDs = append(payload.RepositoryIDs, strconv.FormatInt(id, 10))
			}
		}
		if _, err := in.events.Append(ctx, tx, model.Event{Type: model.GitHubRepositoryInvalidatedEvent, Actor: gitHubAuthorityActor, Payload: payload}); err != nil {
			return false, ended, fmt.Errorf("append %s: %w", model.GitHubRepositoryInvalidatedEvent, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, ended, err
	}
	return true, ended, nil
}
