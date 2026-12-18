package githubapp

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrNoPullRequestsWrite means the installation lacks the grant needed to close stale pull requests.
var ErrNoPullRequestsWrite = errors.New("the installation lacks pull_requests: write")

// PullRequestsGrantError identifies the installation whose grant lacks pull_requests: write.
type PullRequestsGrantError struct {
	InstallationID int64
}

func (e *PullRequestsGrantError) Error() string {
	return fmt.Sprintf("installation %d lacks pull_requests: write", e.InstallationID)
}

func (e *PullRequestsGrantError) Unwrap() error { return ErrNoPullRequestsWrite }

// RepositoryPullRequestsToken mints the token for closing stale pull requests in one repository.
// It grants pull_requests write and does not enter the ordinary installation token cache.
func (c *Client) RepositoryPullRequestsToken(ctx context.Context, owner, repo string) (string, time.Time, error) {
	return c.repositoryScopedToken(ctx, owner, repo, "pull_requests", "write", func(id int64) error {
		return &PullRequestsGrantError{InstallationID: id}
	})
}
