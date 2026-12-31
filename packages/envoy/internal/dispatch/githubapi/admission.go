package githubapi

import "context"

// RepositoryGate says whether repository (owner/name) is hidden from one caller: projects name it,
// and the caller sees none of them. It reads the caller's access again each time, so a caller that
// has waited asks it again before it is answered.
type RepositoryGate func(ctx context.Context, repository string) (hidden bool, err error)

// RepositoryItemKind identifies the metadata needed for an item decision.
type RepositoryItemKind string

const (
	RepositoryItemNumber RepositoryItemKind = "number"
	RepositoryItemCommit RepositoryItemKind = "commit"
	RepositoryItemBranch RepositoryItemKind = "branch"
)

// RepositoryItem names a number, a commit or a head branch within one repository.
type RepositoryItem struct {
	Kind RepositoryItemKind
	ID   string
}

// RepositoryItemUse discloses no protected claim identity.
type RepositoryItemUse struct {
	Hidden         bool
	UnobservedKind bool
	EveryProject   bool
}

// RepositoryItemGate applies the same item decision after each external wait.
type RepositoryItemGate func(context.Context, string, RepositoryItem) (RepositoryItemUse, error)

// ObservedPullRequestQueuer records that number of repository (owner/name) is a pull request whose
// words Dispatch has not read, so that they are read.
type ObservedPullRequestQueuer func(ctx context.Context, repository string, number int) error
