package mergebotgithub

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// PullRequestComments reads and posts the comments of a repository's pull requests with the
// repository's land profile, GITHUB_MERGE_BOT_LAND under the name its LandWrites gives it, whose
// Pull requests: write GitHub's permission table names for a comment on a pull request.
type PullRequestComments struct{ writes LandWrites }

// PullRequestComments is w's comments on pull requests, through w's client and grants.
func (w LandWrites) PullRequestComments() PullRequestComments {
	return PullRequestComments{writes: w}
}

// ListPullRequestComments answers the comments of the pull request number in repo (owner/name) that
// the bot user of the App whose token the land profile holds (brokertokens.WriterAppSlug) wrote.
// Anyone who can read a public repository can comment on its pull requests, so no other comment
// is the bot's.
func (c PullRequestComments) ListPullRequestComments(ctx context.Context, repo string, number int) ([]githubapp.IssueComment, error) {
	call, err := c.writes.write(ctx, repo, c.writes.landProfile(repo, false))
	if err != nil {
		return nil, err
	}
	comments, err := c.writes.client.ListIssueCommentsSince(call.ctx, call.grant.Placeholder, call.owner, call.name, number, time.Unix(0, 0))
	if err != nil {
		return nil, call.failure(err)
	}
	return slices.DeleteFunc(comments, func(comment githubapp.IssueComment) bool {
		return !strings.EqualFold(comment.UserLogin, brokertokens.WriterAppSlug+"[bot]") || comment.AppID != 0 && comment.AppID != brokertokens.WriterAppID
	}), nil
}

// CreatePullRequestComment posts body as a comment on the pull request number in repo (owner/name)
// and answers the comment GitHub stored.
func (c PullRequestComments) CreatePullRequestComment(ctx context.Context, repo string, number int, body string) (githubapp.IssueComment, error) {
	call, err := c.writes.write(ctx, repo, c.writes.landProfile(repo, false))
	if err != nil {
		return githubapp.IssueComment{}, err
	}
	comment, err := c.writes.client.CreateIssueComment(call.ctx, call.grant.Placeholder, call.owner, call.name, number, body)
	if err != nil {
		return githubapp.IssueComment{}, call.failure(err)
	}
	return comment, nil
}
