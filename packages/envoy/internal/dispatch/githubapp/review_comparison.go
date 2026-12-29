package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// ReadReviewPullBase verifies the repository and exact head, plus the pull ID when one is available.
func (c *Client) ReadReviewPullBase(ctx context.Context, owner, repo string, repositoryID, pullID int64, number int, head string) (string, error) {
	token, err := c.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return "", err
	}
	body, _, err := c.readRepositoryJSON(ctx, token, RepoPath(owner, repo)+"/pulls/"+strconv.Itoa(number), owner+"/"+repo)
	if err != nil {
		return "", err
	}
	type tip struct {
		SHA  string           `json:"sha"`
		Repo scopedRepository `json:"repo"`
	}
	var pull struct {
		ID     int64 `json:"id"`
		Number int   `json:"number"`
		Base   tip   `json:"base"`
		Head   tip   `json:"head"`
	}
	if err := json.Unmarshal(body, &pull); err != nil {
		return "", fmt.Errorf("decode the original review pull: %w", ShownErr(err))
	}
	if repositoryID <= 0 || pull.Number != number || pullID > 0 && pull.ID != pullID || pull.Head.SHA != head ||
		pull.Base.Repo.ID != repositoryID || pull.Head.Repo.ID != repositoryID ||
		!strings.EqualFold(pull.Base.Repo.FullName, owner+"/"+repo) || !strings.EqualFold(pull.Head.Repo.FullName, owner+"/"+repo) {
		return "", fmt.Errorf("the original review pull %s/%s#%d did not confirm the same identity and head", owner, repo, number)
	}
	return pull.Base.SHA, nil
}
