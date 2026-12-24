package github

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"time"
)

const listCap = 1000

const (
	ListingMargin        = 6 * time.Hour
	ListingDisorderLimit = 3 * time.Hour
	listingPage          = 100
)

type NamedListing struct {
	Artifacts []Artifact
	Disorder  time.Duration
}

var errUnsettled = errors.New("the listing did not settle")

func (c *Client) WorkflowRuns(ctx context.Context, workflow string, from, through time.Time) ([]Run, error) {
	if !from.Before(through) {
		return nil, nil
	}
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

func (c *Client) NamedArtifacts(ctx context.Context, name string, since time.Time) (NamedListing, error) {
	began := c.now()
	seen := map[int64]bool{}
	var disorder time.Duration
	var last error
	for range 2 {
		var walks [2]NamedListing
		var err error
		for i := range walks {
			walks[i], err = c.walkNamed(ctx, name, since)
			disorder = max(disorder, walks[i].Disorder)
			for _, id := range createdBefore(walks[i].Artifacts, began) {
				seen[id] = true
			}
			if err != nil {
				break
			}
		}
		if err != nil {
			if !errors.Is(err, errUnsettled) {
				return NamedListing{}, err
			}
			last = err
			continue
		}
		a, b := createdBefore(walks[0].Artifacts, began), createdBefore(walks[1].Artifacts, began)
		if !slices.Equal(a, b) {
			last = fmt.Errorf("%w: two walks gave %d and %d artifacts created between %s and %s", errUnsettled, len(a), len(b),
				since.UTC().Format(time.RFC3339), began.UTC().Format(time.RFC3339))
			continue
		}
		if len(b) != len(seen) {
			last = fmt.Errorf("%w: %d artifacts created between %s and %s that an earlier walk gave are gone", errUnsettled, len(seen)-len(b),
				since.UTC().Format(time.RFC3339), began.UTC().Format(time.RFC3339))
			break
		}
		return NamedListing{Artifacts: walks[1].Artifacts, Disorder: disorder}, nil
	}
	return NamedListing{Disorder: disorder}, fmt.Errorf("GET /repos/%s/actions/artifacts?name=%s: %w", c.repo, url.QueryEscape(name), last)
}

func createdBefore(artifacts []Artifact, t time.Time) []int64 {
	ids := map[int64]bool{}
	for _, a := range artifacts {
		if a.CreatedAt.Before(t) {
			ids[a.ID] = true
		}
	}
	return slices.Sorted(maps.Keys(ids))
}

func (c *Client) walkNamed(ctx context.Context, name string, since time.Time) (NamedListing, error) {
	var out NamedListing
	seen := map[int64]bool{}
	floor := since.Add(-ListingMargin)
	var oldest time.Time
	for page := 1; ; page++ {
		var list struct {
			TotalCount int        `json:"total_count"`
			Artifacts  []Artifact `json:"artifacts"`
		}
		path := fmt.Sprintf("/actions/artifacts?name=%s&per_page=%d&page=%d", url.QueryEscape(name), listingPage, page)
		if err := c.getJSON(ctx, path, &list); err != nil {
			return NamedListing{}, err
		}
		old := len(list.Artifacts) == listingPage
		pageOldest := oldest
		for _, a := range list.Artifacts {
			if !a.CreatedAt.Before(floor) {
				old = false
			}
			if seen[a.ID] {
				continue
			}
			seen[a.ID] = true
			if !oldest.IsZero() && a.CreatedAt.Sub(oldest) > out.Disorder {
				out.Disorder = a.CreatedAt.Sub(oldest)
			}
			if pageOldest.IsZero() || a.CreatedAt.Before(pageOldest) {
				pageOldest = a.CreatedAt
			}
			if !a.CreatedAt.Before(since) {
				out.Artifacts = append(out.Artifacts, a)
			}
		}
		oldest = pageOldest
		switch {
		case old:
			return out, nil
		case len(list.Artifacts) < listingPage || page*listingPage >= list.TotalCount:
			if len(seen) != list.TotalCount {
				return out, fmt.Errorf("%w: the list of %s ended at %d distinct of the %d artifacts GitHub counts", errUnsettled, name, len(seen), list.TotalCount)
			}
			return out, nil
		}
	}
}
