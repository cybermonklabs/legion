package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/github"
)

// applyRepositoryDefaultBranch applies a change of a repository's default branch, the envelope
// kind contracts.GitHubRepositoryDefaultBranchKind: in one transaction that claims the delivery, it
// clears what Dispatch stored of GitHub's read of the repository, by its id and its name
// (forgetEndedRepositoryNames). The change ends no authority: it moves no generation and appends no
// github_repository.invalidated. It asks GitHub nothing.
func (in *Intake) applyRepositoryDefaultBranch(ctx context.Context, envelope *contracts.Envelope, repo string) error {
	var payload struct {
		RepositoryID   string `json:"repository_id"`
		InstallationID string `json:"installation_id"`
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
		return fmt.Errorf("%w: %w", errMalformedPayload, err)
	}
	id, err := strconv.ParseInt(payload.RepositoryID, 10, 64)
	if err != nil || id <= 0 || repo == "" {
		return fmt.Errorf("%w: a %s envelope names no repository id or name", errMalformedPayload, contracts.GitHubRepositoryDefaultBranchKind)
	}
	if deliveryIDOf(ctx) == "" {
		return fmt.Errorf("%w: a %s envelope names no delivery", errMalformedPayload, contracts.GitHubRepositoryDefaultBranchKind)
	}
	applied, err := in.forgetRepositoryFacts(ctx, github.AuthorityChange{RepositoryIDs: []int64{id}, Repositories: []string{strings.ToLower(repo)}})
	if err != nil {
		return fmt.Errorf("clear the stored facts of %s after a change of its default branch: %w", repo, err)
	}
	if !applied {
		in.tuning.log.Info("dispatch delivery: a repository default-branch change was applied before; it clears nothing again",
			"delivery_guid", envelope.SourceEventID, "repository_id", id, "installation_id", payload.InstallationID)
		return nil
	}
	in.tuning.log.Info("dispatch delivery: applied a repository default-branch change",
		"delivery_guid", envelope.SourceEventID, "repository_id", id, "installation_id", payload.InstallationID)
	return nil
}

func (in *Intake) forgetRepositoryFacts(ctx context.Context, change github.AuthorityChange) (bool, error) {
	tx, err := duty.BeginFenced(ctx, in.pool, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	claimed, err := claimEffect(ctx, tx, effectRepositoryDefaultBranch)
	if err != nil || !claimed {
		return false, err
	}
	if err := forgetEndedRepositoryNames(ctx, tx, change); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}
