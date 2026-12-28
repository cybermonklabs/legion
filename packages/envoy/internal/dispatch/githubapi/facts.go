package githubapi

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
)


// Facts is what Dispatch stores from GitHub's events, read for the proxy (githubfacts.Store).
// Each method answers false where the store holds no answer it can stand behind, and the proxy
// then reads GitHub.
type Facts interface {
	PullRequest(ctx context.Context, repository string, number int) (PullRequest, bool, error)
	Head(ctx context.Context, repository, sha string) (Head, bool, error)
}

// PullRequest is a pull request as the proxy answers it from Facts: the fields the dashboard reads
// of GitHub's pull request, as GitHub writes them (state open or closed, and merged).
type PullRequest struct {
	Head   PullRequestHead `json:"head"`
	Merged bool            `json:"merged"`
	State  string          `json:"state"`
	Title  string          `json:"title"`
}

// PullRequestHead is the commit a pull request's branch stands at.
type PullRequestHead struct {
	SHA string `json:"sha"`
}

// Head is a commit's check runs and workflow runs as Facts holds them, each in the order the proxy
// pages them.
type Head struct {
	CheckRuns    []CheckRun
	WorkflowRuns []WorkflowRun
}

type storedAnswer func(ctx context.Context, facts Facts, target storedTarget) ([]byte, bool, error)

type storedTarget struct {
	repository, group, path, rawQuery string
}

func storedPullRequest(ctx context.Context, facts Facts, target storedTarget) ([]byte, bool, error) {
	if target.group != "pulls" {
		return nil, false, nil
	}
	number, err := strconv.Atoi(target.path[strings.LastIndexByte(target.path, '/')+1:])
	if err != nil {
		return nil, false, nil
	}
	pull, ok, err := facts.PullRequest(ctx, target.repository, number)
	if err != nil || !ok {
		return nil, false, err
	}
	return answerOf(pull)
}

func storedCheckRuns(ctx context.Context, facts Facts, target storedTarget) ([]byte, bool, error) {
	head, ok, err := facts.Head(ctx, target.repository, target.group)
	if err != nil || !ok {
		return nil, false, err
	}
	return answerOf(checkRuns{CheckRuns: pageOf(head.CheckRuns, target.rawQuery)})
}

func storedWorkflowRuns(ctx context.Context, facts Facts, target storedTarget) ([]byte, bool, error) {
	query, err := url.ParseQuery(target.rawQuery)
	if err != nil {
		return nil, false, nil
	}
	head, ok, err := facts.Head(ctx, target.repository, query.Get(workflowRunsCommit))
	if err != nil || !ok {
		return nil, false, err
	}
	return answerOf(workflowRuns{TotalCount: len(head.WorkflowRuns), WorkflowRuns: pageOf(head.WorkflowRuns, target.rawQuery)})
}

func pageOf[T any](items []T, rawQuery string) []T {
	query, _ := url.ParseQuery(rawQuery)
	size := 30
	if text := query.Get("per_page"); text != "" {
		switch n, err := strconv.Atoi(text); {
		case err != nil:
			size = 100
		case n > 0:
			size = min(n, 100)
		}
	}
	number := 1
	if text := query.Get("page"); text != "" {
		switch n, err := strconv.Atoi(text); {
		case err != nil:
			return []T{}
		case n > 1:
			number = n
		}
	}
	if number-1 >= (len(items)+size-1)/size {
		return []T{}
	}
	start := (number - 1) * size
	return items[start:min(start+size, len(items))]
}

func answerOf(answer any) ([]byte, bool, error) {
	body, err := json.Marshal(answer)
	if err != nil {
		return nil, false, err
	}
	return append(body, '\n'), true, nil
}
