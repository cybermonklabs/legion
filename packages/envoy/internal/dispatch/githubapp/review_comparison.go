package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// ProveReviewPull reads the exact original pull through Dispatch's installed read client.
// Both sides must belong to the repository whose contents access was proved.
func (c *Client) ProveReviewPull(ctx context.Context, owner, repo string, repositoryID int64, number int, base, head string) error {
	token, err := c.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return err
	}
	body, _, err := c.readRepositoryJSON(ctx, token, RepoPath(owner, repo)+"/pulls/"+strconv.Itoa(number), owner+"/"+repo)
	if err != nil {
		return err
	}
	type tip struct {
		SHA  string           `json:"sha"`
		Repo scopedRepository `json:"repo"`
	}
	var pull struct {
		Number int `json:"number"`
		Base   tip `json:"base"`
		Head   tip `json:"head"`
	}
	if err := json.Unmarshal(body, &pull); err != nil {
		return fmt.Errorf("decode the original review pull: %w", ShownErr(err))
	}
	if repositoryID <= 0 || pull.Number != number || pull.Base.SHA != base || pull.Head.SHA != head ||
		pull.Base.Repo.ID != repositoryID || pull.Head.Repo.ID != repositoryID ||
		!strings.EqualFold(pull.Base.Repo.FullName, owner+"/"+repo) || !strings.EqualFold(pull.Head.Repo.FullName, owner+"/"+repo) {
		return fmt.Errorf("the original review pull %s/%s#%d did not confirm the same repository and revisions", owner, repo, number)
	}
	return nil
}
