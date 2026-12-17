package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// errGitHubAuthorityNotApplied is a GitHub authority event whose durable application failed: its
// transaction did not commit, so no generation moved, no connection ended and no delivery record
// was written (applyGitHubAuthority). deliver hands the envelope back rather than acknowledge it,
// as it hands back a head row that was not stored, since nothing else ends that authority before
// its own bound (24 hours for a visibility decision, one hour for a private-reader proof).
var errGitHubAuthorityNotApplied = errors.New("the authority a GitHub event ends was not stored")

// applyGitHubAuthority applies envelope, a verified GitHub authority event that the listener
// published (contracts.DecodeGitHubAuthorityEvent). repo is the payload's repo, the current full
// name of a repository event's repository, and empty for every other kind.
//
// One transaction holds the whole application: the delivery's record (claimEffect, effect
// github_authority), the end of what the event names (store.EndGitHubAuthority), and the
// notification that tells each Dispatch process to remove its hot copies
// (store.GitHubAuthorityChannel). A delivery that the record holds already writes nothing, so a
// duplicate moves no generation twice. A transaction that fails is errGitHubAuthorityNotApplied,
// and deliver hands the envelope back.
//
// It appends no github_repository.invalidated, the event that would tell each open page to drop
// its snippet copies of the repositories the event names: this release withholds it, as it
// withholds the marked document delete and restore, because its rollback target,
// legion-envoy-v37.0.0, knows no such type. A page of that build answered such an event live
// offers its reload banner, and one stored before a rollback stays in the log its pages read. A
// page of this build keeps its snippet copy of such a repository until it reloads; each process
// still removes its hot copies on the channel's notification, and every snippet request still
// reads the durable generation. A release may append the event again once its rollback target
// knows the type, as this release's pages do.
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
// it applied the delivery (false for a delivery its record already holds) and what it ended. A row
// one of its writes finds held is waited for outside it, in tries that roll back, and the whole
// transaction made again (store.Pool.RunHolding, store.EndGitHubAuthority's tries).
func (in *Intake) endGitHubAuthority(ctx context.Context, change store.GitHubAuthorityChange) (bool, store.GitHubAuthorityEnded, error) {
	var ended store.GitHubAuthorityEnded
	var applied bool
	err := in.pool.RunHolding(ctx, pgx.TxOptions{}, nil, func(tx pgx.Tx) error {
		applied, ended = false, store.GitHubAuthorityEnded{}
		claimed, err := claimEffect(ctx, tx, effectGitHubAuthority)
		if err != nil || !claimed {
			return err
		}
		if ended, err = store.EndGitHubAuthority(ctx, tx, change); err != nil {
			return err
		}
		applied = true
		return nil
	})
	if err != nil {
		return false, ended, err
	}
	return applied, ended, nil
}
