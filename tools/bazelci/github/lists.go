package github

import (
	"context"
	"fmt"
	"net/url"
	"time"
)

// listCap is the most results GitHub's run list returns for one query, whatever its total_count.
const listCap = 1000

// WorkflowRuns lists every run of the workflow file (its base name, ci.yaml) created in
// [from, through), of every event. GitHub returns at most 1,000 runs for one query, so an interval
// that holds more is read in halves.
func (c *Client) WorkflowRuns(ctx context.Context, workflow string, from, through time.Time) ([]Run, error) {
	if !from.Before(through) {
		return nil, nil
	}
	// created's range is inclusive and counts whole seconds.
	last := through.Add(-time.Second)
	query := fmt.Sprintf("created=%s..%s", from.UTC().Format(time.RFC3339), last.UTC().Format(time.RFC3339))
	var all []Run
	for page := 1; ; page++ {
		var list struct {
			TotalCount   int   `json:"total_count"`
			WorkflowRuns []Run `json:"workflow_runs"`
		}
		path := fmt.Sprintf("/actions/workflows/%s/runs?%s&per_page=100&page=%d", url.PathEscape(workflow), query, page)
		if err := c.getJSON(ctx, path, &list); err != nil {
			return nil, err
		}
		if list.TotalCount > listCap {
			if through.Sub(from) <= time.Second {
				return nil, fmt.Errorf("%s: %d runs were created in one second, more than one query lists", workflow, list.TotalCount)
			}
			middle := from.Add(through.Sub(from) / 2).Truncate(time.Second)
			if !middle.After(from) {
				middle = from.Add(time.Second)
			}
			first, err := c.WorkflowRuns(ctx, workflow, from, middle)
			if err != nil {
				return nil, err
			}
			second, err := c.WorkflowRuns(ctx, workflow, middle, through)
			if err != nil {
				return nil, err
			}
			return append(first, second...), nil
		}
		for _, r := range list.WorkflowRuns {
			if !r.CreatedAt.Before(from) && r.CreatedAt.Before(through) {
				all = append(all, r)
			}
		}
		if len(list.WorkflowRuns) == 0 || page*100 >= list.TotalCount {
			return all, nil
		}
	}
}

// Commit is one commit of a branch's history, with its tree and its committer's time.
type Commit struct {
	SHA  string
	Tree string
	Date time.Time
}

// BranchCommits lists the commits of branch's history committed since since, newest first.
func (c *Client) BranchCommits(ctx context.Context, branch string, since time.Time) ([]Commit, error) {
	var all []Commit
	for page := 1; ; page++ {
		var list []struct {
			SHA    string `json:"sha"`
			Commit struct {
				Tree struct {
					SHA string `json:"sha"`
				} `json:"tree"`
				Committer struct {
					Date time.Time `json:"date"`
				} `json:"committer"`
			} `json:"commit"`
		}
		path := fmt.Sprintf("/commits?sha=%s&since=%s&per_page=100&page=%d", url.QueryEscape(branch), since.UTC().Format(time.RFC3339), page)
		if err := c.getJSON(ctx, path, &list); err != nil {
			return nil, err
		}
		for _, x := range list {
			if x.SHA == "" || x.Commit.Tree.SHA == "" {
				return nil, fmt.Errorf("GET /repos/%s%s: a commit with no sha or tree", c.repo, path)
			}
			all = append(all, Commit{SHA: x.SHA, Tree: x.Commit.Tree.SHA, Date: x.Commit.Committer.Date})
		}
		if len(list) < 100 {
			return all, nil
		}
	}
}

// GitCommit is one commit's tree and parents, as the git database gives them.
type GitCommit struct {
	SHA     string
	Tree    string
	Parents []string
}

// ReadCommit reads one commit's tree and parents.
func (c *Client) ReadCommit(ctx context.Context, sha string) (*GitCommit, error) {
	var raw struct {
		SHA  string `json:"sha"`
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	path := "/git/commits/" + url.PathEscape(sha)
	if err := c.getJSON(ctx, path, &raw); err != nil {
		return nil, err
	}
	if raw.SHA != sha || raw.Tree.SHA == "" {
		return nil, fmt.Errorf("GET /repos/%s%s: commit %q with tree %q", c.repo, path, raw.SHA, raw.Tree.SHA)
	}
	commit := &GitCommit{SHA: raw.SHA, Tree: raw.Tree.SHA}
	for _, p := range raw.Parents {
		commit.Parents = append(commit.Parents, p.SHA)
	}
	return commit, nil
}

// NamedArtifacts lists every artifact of the repository with the name, of every run.
func (c *Client) NamedArtifacts(ctx context.Context, name string) ([]Artifact, error) {
	var all []Artifact
	for page := 1; ; page++ {
		var list struct {
			TotalCount int        `json:"total_count"`
			Artifacts  []Artifact `json:"artifacts"`
		}
		if err := c.getJSON(ctx, fmt.Sprintf("/actions/artifacts?name=%s&per_page=100&page=%d", url.QueryEscape(name), page), &list); err != nil {
			return nil, err
		}
		all = append(all, list.Artifacts...)
		if len(list.Artifacts) == 0 || len(all) >= list.TotalCount {
			return all, nil
		}
	}
}
