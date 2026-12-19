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

// errGitHubAuthorityNotApplied is a GitHub authority event whose durable application failed: its
// transaction did not commit, so no generation moved, no connection ended and no delivery record
// was written (applyGitHubAuthority). deliver hands the envelope back rather than acknowledge it,
// as it hands back a head row that was not stored, since nothing else ends that authority before
// its own bound (24 hours for a visibility decision, one hour for a private-reader proof).
var errGitHubAuthorityNotApplied = errors.New("the authority a GitHub event ends was not stored")

// gitHubAuthorityActor writes every github_repository.invalidated: a system actor, since GitHub
// and no person or session caused the change. Broker.Notify is false for a system actor.
var gitHubAuthorityActor = model.Actor{Kind: "system", ID: "github-events"}

// applyGitHubAuthority applies envelope, a verified GitHub authority event that the listener
// published (contracts.DecodeGitHubAuthorityEvent). repo is the payload's repo, the current full
// name of a repository event's repository, and empty for every other kind.
//
// One transaction holds the whole application: the delivery's record (claimEffect, effect
// github_authority), the end of what the event names (store.EndGitHubAuthority), the
// github_repository.invalidated event that tells each open page, and the notification that tells
// each Dispatch process to remove its hot copies (store.GitHubAuthorityChannel). A delivery that
// the record holds already writes nothing, so a duplicate moves no generation twice. A
// transaction that fails is errGitHubAuthorityNotApplied, and deliver hands the envelope back.
//
// What each kind ends:
//
//   - repository, whatever its action: the generation of the repository by its numeric id, and
//     by its current name in lower case, as its rows hold it, which ends a cold read that started
//     before the event and has no id on its row yet. A publicized event ends authority too: the next read asks
//     GitHub again, and GitHub's answer, not the event, decides what the reader gets.
//   - installation and installation_repositories: the generation of each repository that the
//     event lists, or of every repository where the listener could not carry the list whole. An
//     event that lists none, such as a suspension, records the delivery and ends nothing.
//   - github_app_authorization revoked: every connection of that GitHub user, and that user's
//     reader proofs. Another action of the kind records the delivery and ends nothing.
//
// A payload of an authority kind that cannot be read is errMalformedPayload, which deliver logs
// and acknowledges: the same payload delivered again cannot be read either. So is an event with
// no delivery id, since no record could hold its application once.
func (in *Intake) applyGitHubAuthority(ctx context.Context, envelope *contracts.Envelope, repo string) error {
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
	return nil
}

// endGitHubAuthority runs applyGitHubAuthority's one transaction for change, and answers whether
// it applied the delivery (false for a delivery its record already holds) and what it ended. The
// event it appended goes to the broker once the commit has returned (events.Broker.Publish), as
// every committed event does, which is what counts it.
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
	var invalidated []model.Event
	if len(change.RepositoryIDs) > 0 || change.EveryRepository {
		payload := model.GitHubRepositoryInvalidatedEventPayload{RepositoryIDs: []string{}, EveryRepository: change.EveryRepository}
		if !change.EveryRepository {
			payload.RepositoryIDs = make([]string, 0, len(change.RepositoryIDs))
			for _, id := range change.RepositoryIDs {
				payload.RepositoryIDs = append(payload.RepositoryIDs, strconv.FormatInt(id, 10))
			}
		}
		event, err := in.events.Append(ctx, tx, model.Event{Type: model.GitHubRepositoryInvalidatedEvent, Actor: gitHubAuthorityActor, Payload: payload})
		if err != nil {
			return false, ended, fmt.Errorf("append %s: %w", model.GitHubRepositoryInvalidatedEvent, err)
		}
		invalidated = append(invalidated, event)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, ended, err
	}
	committedAt := in.events.Now()
	projectionCommitted(ctx, projectionGitHubAuthority, committedAt)
	if len(invalidated) > 0 {
		in.events.Publish(committedAt, invalidated...)
	}
	return true, ended, nil
}
