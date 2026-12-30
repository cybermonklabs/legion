package delivery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var errGitHubAuthorityNotApplied = errors.New("the authority a GitHub event ends was not stored")

var errGrantNotMarked = errors.New("the architecture sources a GitHub grant reaches were not marked")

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
		marked, err := in.markGrant(ctx, event.InstallationID, event.Account)
		if err != nil {
			return fmt.Errorf("%w: delivery %s (%s %s): %w", errGrantNotMarked, event.Delivery, event.Kind, event.Action, err)
		}
		if marked > 0 {
			in.pushes.Wake()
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
	var reach *architectureReach
	if in.pushes != nil && event.Kind != contracts.GitHubAuthorityKindAuthorization {
		reach = &architectureReach{installationID: event.InstallationID, account: event.Account}
		if event.Kind == contracts.GitHubAuthorityKindRepository {
			reach.repo = repo
		}
	}
	applied, ended, err := in.endGitHubAuthority(ctx, change, reach)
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
	if reach != nil && reach.marked > 0 {
		in.pushes.Wake()
	}
	return nil
}

// architectureReach names the architecture sources an end of the App's access reaches
// (ArchitectureImports.MarkReached), and counts those its transaction marked.
type architectureReach struct {
	installationID int64
	account        string
	repo           string
	marked         int64
}

// markGrant marks, in one transaction with the claim of the grant's delivery, each architecture
// source the grant reaches. A delivery the intake receives again claims nothing and marks nothing.
// The transaction is fenced by the intake's hold, as endGitHubAuthority's is: a process whose hold
// another process has since taken claims and marks nothing (duty.ErrFenced).
func (in *Intake) markGrant(ctx context.Context, installationID int64, account string) (int64, error) {
	tx, err := duty.BeginFenced(ctx, in.pool, pgx.TxOptions{})
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	claimed, err := claimEffect(ctx, tx, effectGitHubAuthority)
	if err != nil || !claimed {
		return 0, err
	}
	marked, err := in.pushes.MarkReached(ctx, tx, installationID, account, "")
	if err != nil {
		return 0, err
	}
	return marked, tx.Commit(ctx)
}

func (in *Intake) endGitHubAuthority(ctx context.Context, change store.GitHubAuthorityChange, reach *architectureReach) (bool, store.GitHubAuthorityEnded, error) {
	var ended store.GitHubAuthorityEnded
	tx, err := duty.BeginFenced(ctx, in.pool, pgx.TxOptions{})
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
	if reach != nil {
		if reach.marked, err = in.pushes.MarkReached(ctx, tx, reach.installationID, reach.account, reach.repo); err != nil {
			return false, ended, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, ended, err
	}
	in.events.Committed(invalidated...)
	return true, ended, nil
}
