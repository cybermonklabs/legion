package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
)

// CheckRun is one check run as GitHub names it: its id, its name and the commit it was made for.
// GitHub names the check run of a job after the job's name, the check run of each leg of a matrix
// job after the job's name with the leg's matrix values in parentheses, and the check run of a
// job of a called (reusable) workflow after the calling job's name, " / " and the name the called
// job's own check run would have. A name that ends in parentheses can be a job or a leg, and a
// name that holds " / " a called job, or a job or a leg whose own name or matrix values hold it,
// so the name alone does not say which job ran, whether it is a leg or whether it was called.
type CheckRun struct {
	ID      int64
	Name    string
	HeadSHA string
}

// CheckRun reads one check run of owner/repo by its id (`GET /repos/{owner}/{repo}/check-runs/{id}`,
// with an installation token that reads checks). A 403 or 404 is ErrRepositoryUnreadable, as every
// repository read's is (CheckRepositoryResponse). An answer that is not the run asked for, or that
// names no name or no whole commit, is an error and never a run, since a caller holds a result to
// exactly these facts.
func (c *Client) CheckRun(ctx context.Context, token, owner, repo string, id int64) (CheckRun, error) {
	if c == nil {
		return CheckRun{}, ErrNoAppKey
	}
	repoFull := owner + "/" + repo
	body, _, err := c.readRepositoryJSON(ctx, token, repoPath(owner, repo)+"/check-runs/"+strconv.FormatInt(id, 10), repoFull)
	if err != nil {
		return CheckRun{}, err
	}
	var answer struct {
		ID      int64  `json:"id"`
		Name    string `json:"name"`
		HeadSHA string `json:"head_sha"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return CheckRun{}, fmt.Errorf("decode check run %d of %s: %w", id, repoFull, err)
	}
	if answer.ID != id || answer.Name == "" || !commitSHA.MatchString(answer.HeadSHA) {
		return CheckRun{}, fmt.Errorf("check run %d of %s: GitHub answered the run %d named %q at %q, not the run asked for with a name and a whole commit",
			id, repoFull, answer.ID, answer.Name, answer.HeadSHA)
	}
	return CheckRun{ID: answer.ID, Name: answer.Name, HeadSHA: answer.HeadSHA}, nil
}
