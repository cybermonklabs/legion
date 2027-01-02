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
	"github.com/sjawhar/envoy/githubauthorityevents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

var errGrantNotMarked = errors.New("the architecture sources a GitHub grant reaches were not marked")

var gitHubAuthorityActor = model.Actor{Kind: "system", ID: "github-events"}

func (in *Intake) applyGitHubAuthority(ctx context.Context, envelope *listenerwire.Envelope) error {
	event, ok, err := githubauthorityevents.Decode(*envelope)
	if err != nil {
		return fmt.Errorf("%w: %w", errMalformedPayload, err)
	}
	if !ok {
		return nil
	}
	if deliveryIDOf(ctx) == "" {
		return fmt.Errorf("%w: a %s event names no delivery", errMalformedPayload, event.Kind)
	}
	if event.Grants() {
		in.tuning.log.Info("dispatch delivery: a GitHub authority event grants access; it ends nothing",
			"delivery_guid", event.Delivery, "kind", event.Kind, "action", event.Action, "installation_id", event.InstallationID)
		if in.pushes == nil || event.Kind == githubauthorityevents.KindInstallationRepositories && len(event.AddedRepositories) == 0 {
			return nil
		}
		if err := in.markGrant(ctx, event); err != nil {
			return fmt.Errorf("%w: delivery %s (%s %s): %w", errGrantNotMarked, event.Delivery, event.Kind, event.Action, err)
		}
		return nil
	}
	change := github.AuthorityChange{RepositoryIDs: event.RepositoryIDs, EveryRepository: event.EveryRepository}
	var observation *github.RepositoryObservation
	switch event.Kind {
	case githubauthorityevents.KindRepository:
		if event.Repository != "" {
			change.Repositories = append(change.Repositories, strings.ToLower(event.Repository))
		}
		if event.PreviousRepository != "" && !strings.EqualFold(event.Repository, event.PreviousRepository) {
			change.Repositories = append(change.Repositories, strings.ToLower(event.PreviousRepository))
		}
		if (event.Action == "renamed" || event.Action == "transferred") &&
			event.Repository != "" && event.PreviousRepository != "" && envelope.IssuedAt > 0 {
			observation = &github.RepositoryObservation{
				Source: github.RepositoryObservationDelivery, SourceKey: event.Delivery,
				RepositoryID: event.RepositoryIDs[0], Repository: event.Repository,
				PreviousRepository: event.PreviousRepository, Action: event.Action,
				ObservedAt: time.UnixMilli(envelope.IssuedAt),
			}
		}
	case githubauthorityevents.KindAuthorization:
		if event.Action == "revoked" {
			change.GitHubUserID = event.GitHubUserID
		}
	}
	applied, ended, err := in.endGitHubAuthority(ctx, change, observation)
	if err != nil {
		return fmt.Errorf("end the authority that a GitHub event ends (%s %s): %w", event.Kind, event.Action, err)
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

// markGrant marks, in one transaction with the claim of the grant's delivery, each architecture
// source the grant reaches. A delivery the intake receives again claims nothing and marks nothing.
// The transaction is fenced by the intake's hold, as endGitHubAuthority's is: a process whose hold
// another process has since taken claims and marks nothing (duty.ErrFenced).
func (in *Intake) markGrant(ctx context.Context, event githubauthorityevents.Event) error {
	tx, err := duty.BeginFenced(ctx, in.pool, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	claimed, err := claimEffect(ctx, tx, effectGitHubAuthority)
	if err != nil || !claimed {
		return err
	}
	if err := in.pushes.MarkGranted(ctx, tx, event.InstallationID, event.Account, event.AddedRepositories); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (in *Intake) endGitHubAuthority(ctx context.Context, change github.AuthorityChange, observation *github.RepositoryObservation) (bool, github.AuthorityEnded, error) {
	var ended github.AuthorityEnded
	tx, err := duty.BeginFenced(ctx, in.pool, pgx.TxOptions{})
	if err != nil {
		return false, ended, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if observation != nil {
		if _, err := github.RecordRepositoryObservation(ctx, tx, *observation); err != nil {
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
	if ended, err = github.EndAuthority(ctx, tx, change); err != nil {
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
		event, err := in.events.Append(ctx, tx, model.GitHubRepositoryInvalidated.New(model.Event{}, gitHubAuthorityActor, payload))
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
