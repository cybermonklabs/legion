package delivery

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const pullRequestURLPattern = refs.PullRequestURLPattern

// SharedPullRequestHeadRepo reads the repository of a stored open or merged issue pull request
// that has held both commits as heads, the first by repository and number where several have.
// An empty repository means no such pull request is stored.
func (a *Attributor) SharedPullRequestHeadRepo(ctx context.Context, q store.Queryer, issue, from, to string) (string, error) {
	heads, err := a.HeadsAttributedTo(ctx, q, issue, HeadAnswers{}, nil, &[2]string{from, to})
	if err != nil {
		return "", err
	}
	if len(heads) == 0 {
		return "", nil
	}
	return heads[0].Repo, nil
}
