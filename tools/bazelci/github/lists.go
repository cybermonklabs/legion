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

// BranchCommits lists the commits GitHub's commits API lists on branch, committed in
// [since, until], newest first.
func (c *Client) BranchCommits(ctx context.Context, branch string, since, until time.Time) ([]string, error) {
	var all []string
	for page := 1; ; page++ {
		var list []struct {
			SHA string `json:"sha"`
		}
		path := fmt.Sprintf("/commits?sha=%s&since=%s&until=%s&per_page=100&page=%d", url.QueryEscape(branch),
			url.QueryEscape(since.UTC().Format(time.RFC3339)), url.QueryEscape(until.UTC().Format(time.RFC3339)), page)
		if err := c.getJSON(ctx, path, &list); err != nil {
			return nil, err
		}
		for _, x := range list {
			if x.SHA == "" {
				return nil, fmt.Errorf("GET /repos/%s%s: a commit with no sha", c.repo, path)
			}
			all = append(all, x.SHA)
		}
		if len(list) < 100 {
			return all, nil
		}
	}
}

// NamedArtifacts lists the repository's artifacts named name, of every run, created at or after
// since. GitHub lists them newest first, so the list stops at the first page that reaches back
// before since. A list that ends before it reaches since and before it holds every artifact
// GitHub counts (a cap, or a page lost) is an error: what it did not list is unknown.
func (c *Client) NamedArtifacts(ctx context.Context, name string, since time.Time) ([]Artifact, error) {
	var all []Artifact
	listed := 0
	for page := 1; ; page++ {
		var list struct {
			TotalCount int        `json:"total_count"`
			Artifacts  []Artifact `json:"artifacts"`
		}
		path := fmt.Sprintf("/actions/artifacts?name=%s&per_page=100&page=%d", url.QueryEscape(name), page)
		if err := c.getJSON(ctx, path, &list); err != nil {
			return nil, err
		}
		listed += len(list.Artifacts)
		older := false
		for _, a := range list.Artifacts {
			if a.CreatedAt.Before(since) {
				older = true
				continue
			}
			all = append(all, a)
		}
		switch {
		case older:
			return all, nil
		case len(list.Artifacts) == 0 || page*100 >= list.TotalCount:
			if listed < list.TotalCount {
				return nil, fmt.Errorf("GET /repos/%s%s: the list of %s ended at %d of the %d artifacts GitHub counts, none of them before %s",
					c.repo, path, name, listed, list.TotalCount, since.UTC().Format(time.RFC3339))
			}
			return all, nil
		}
	}
}

// OldestNamedArtifact is the repository's oldest artifact named name, of every run: the last
// entry of GitHub's newest-first list. ok is false where it lists none.
func (c *Client) OldestNamedArtifact(ctx context.Context, name string) (Artifact, bool, error) {
	var list struct {
		TotalCount int        `json:"total_count"`
		Artifacts  []Artifact `json:"artifacts"`
	}
	path := func(page int) string {
		return fmt.Sprintf("/actions/artifacts?name=%s&per_page=1&page=%d", url.QueryEscape(name), page)
	}
	if err := c.getJSON(ctx, path(1), &list); err != nil {
		return Artifact{}, false, err
	}
	if list.TotalCount == 0 || len(list.Artifacts) == 0 {
		return Artifact{}, false, nil
	}
	if list.TotalCount > 1 {
		if err := c.getJSON(ctx, path(list.TotalCount), &list); err != nil {
			return Artifact{}, false, err
		}
		if len(list.Artifacts) == 0 {
			return Artifact{}, false, fmt.Errorf("GET /repos/%s%s: the last page holds no artifact", c.repo, path(list.TotalCount))
		}
	}
	return list.Artifacts[0], true, nil
}
