package mergebotgithub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
)

func (r Reads) LastPackageCommit(ctx context.Context, repo, commit, pkg string) (string, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return "", err
	}
	token, err := r.client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return "", err
	}
	query := url.Values{"sha": {commit}, "path": {pkg}}
	var last string
	err = r.client.ReadListPages(ctx, token, githubapp.RepoPath(owner, name)+"/commits?"+query.Encode(), 1, 1, 1<<20, nil, func(body []byte) (bool, error) {
		var commits []struct {
			SHA string `json:"sha"`
		}
		if err := json.Unmarshal(body, &commits); err != nil {
			return false, err
		}
		if len(commits) > 1 || len(commits) == 1 && commits[0].SHA == "" {
			return false, fmt.Errorf("package history returned no usable latest commit")
		}
		if len(commits) == 1 {
			last = commits[0].SHA
		}
		return true, nil
	})
	return last, err
}
