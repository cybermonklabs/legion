package delivery

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
)

// CodegraphDefaultBranch is what the intake hands the CodeGraph scheduler for GitHub's
// `repository` `edited` event that changes a repository's default branch
// (codegraphsched.Admin.DefaultBranchChanged; ruling 213 item 5): the repository's immutable ID and
// name, and the branches it changed from and to. The scheduler moves the source to the new branch,
// marks its chains due and wakes its role. Only GitHub's own envelope names a change
// (contracts.DecodeGitHubDefaultBranchChange), as only it names a push CodeGraph trusts.
type CodegraphDefaultBranch struct {
	RepositoryID int64
	Repo         string
	From, To     string
}

var errCodegraphDefaultBranchNotChanged = errors.New("the default-branch change did not reach the CodeGraph scheduler")

// applyDefaultBranchChange hands a default-branch change to the CodeGraph scheduler. A failure is
// one of the event's authority part, which the intake hands back until it lands (fateOf), as it
// hands back a failed push mark; a payload it cannot read is given up.
func (in *Intake) applyDefaultBranchChange(ctx context.Context, envelope *contracts.Envelope) error {
	change, ok, err := contracts.DecodeGitHubDefaultBranchChange(*envelope)
	if err != nil {
		return fmt.Errorf("%w: %w", errMalformedPayload, err)
	}
	if !ok || in.codegraphBranch == nil {
		return nil
	}
	if err := in.codegraphBranch(ctx, CodegraphDefaultBranch{RepositoryID: change.RepositoryID, Repo: change.Repo, From: change.From, To: change.To}); err != nil {
		return fmt.Errorf("%w: %w", errCodegraphDefaultBranchNotChanged, err)
	}
	in.tuning.log.Info("dispatch delivery: handed a default-branch change to CodeGraph", "delivery_guid", change.Delivery,
		"repository_id", change.RepositoryID, "repo", change.Repo, "from", change.From, "to", change.To)
	return nil
}
