package mergebotgithub

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// PullRequestComments reads and writes the comments of a pull request through the App client,
// where the merge bot tells a member with no issue why it left a staging. Each call to GitHub is
// the merge bot's (botRepo), so /metrics and the hourly count hold it in the bot's number.
type PullRequestComments struct {
	client *githubapp.Client
}

// NewPullRequestComments is the comments of pull requests on client.
func NewPullRequestComments(client *githubapp.Client) PullRequestComments {
	return PullRequestComments{client: client}
}

// Comments lists every comment of pull request number of repo.
func (c PullRequestComments) Comments(ctx context.Context, repo string, number int) ([]githubapp.IssueComment, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	token, err := c.client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	return c.client.ListIssueCommentsSince(ctx, token, owner, name, number, time.Time{})
}

// Comment writes body as a comment on pull request number of repo, with a token that holds
// pull_requests: write on repo alone.
func (c PullRequestComments) Comment(ctx context.Context, repo string, number int, body string) (githubapp.IssueComment, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return githubapp.IssueComment{}, err
	}
	token, _, err := c.client.RepositoryPullRequestsToken(ctx, owner, name)
	if err != nil {
		return githubapp.IssueComment{}, err
	}
	return c.client.CreateIssueComment(ctx, token, owner, name, number, body)
}

// AppIdentity is the numeric id and the slug of the App that writes the comments.
func (c PullRequestComments) AppIdentity(ctx context.Context) (int64, string, error) {
	return c.client.AppIdentity(githubrate.WithCaller(ctx, mergebot.GitHubCaller))
}
