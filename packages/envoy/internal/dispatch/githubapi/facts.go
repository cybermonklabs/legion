package githubapi

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
)

// The dashboard polls a pull request, a head's check runs and a head's workflow runs every 30
// seconds (GitHubLink). Dispatch stores each of them from GitHub's events: a pull request's head,
// state and title from each pull_request event, and a head's check runs and workflow runs in the CI
// record, from the CI lane's deliveries. The proxy answers such a read from Facts, with no call to
// GitHub, and asks Facts on every request, so the first request after an event's write answers
// what the event wrote. A read Facts cannot answer goes to GitHub, conditional on the ETag the
// cache keeps (responseCache).

// Facts is what Dispatch stores from GitHub's events, read for the proxy (githubfacts.Store).
// Each method answers false where the store holds no answer it can stand behind, and the proxy
// then reads GitHub.
type Facts interface {
	// PullRequest is the pull request number of repository (owner/name).
	PullRequest(ctx context.Context, repository string, number int) (PullRequest, bool, error)
	// Head is the check runs and workflow runs of repository at the commit sha, as GitHub lists
	// them at that commit.
	Head(ctx context.Context, repository, sha string) (Head, bool, error)
}

// HeldHeadFacts is Facts that can also name, for a head it holds no answer of, the revision of a
// head that only receipts the listener stored before it published their copies hold (first
// receipts, githubfacts.Store.HeadOrRevision). Such a receipt holds the head as main's receipt does at
// the same position of the receipt stream, so the proxy reads GitHub there; it can stay where the
// listener ended between its two receipts, so the proxy keeps GitHub's answer of the head while the
// revision stands (responseCache.readKept), and such a receipt costs one read of each kind.
type HeldHeadFacts interface {
	// HeadOrRevision is Head, and where Head answers false only because such receipts hold the head,
	// a nonempty revision that each receipt or copy that changes the head replaces.
	HeadOrRevision(ctx context.Context, repository, sha string) (Head, bool, string, error)
}

// headOf is facts' Head of repository at sha, with its revision where facts names one (HeldHeadFacts).
func headOf(ctx context.Context, facts Facts, repository, sha string) (Head, bool, string, error) {
	if held, ok := facts.(HeldHeadFacts); ok {
		return held.HeadOrRevision(ctx, repository, sha)
	}
	head, ok, err := facts.Head(ctx, repository, sha)
	return head, ok, "", err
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

// storedAnswer is how a kind of read asks Facts: the answer's body, or false where Facts holds no
// answer of it, with the revision under which the proxy keeps GitHub's answer of it ("" for none,
// HeldHeadFacts).
type storedAnswer func(ctx context.Context, facts Facts, target storedTarget) ([]byte, bool, string, error)

// storedTarget is one read the proxy took: the repository, the group its kind fills (the reference
// kind's "pulls" or "issues", the commit of a check-runs read) and the request's path and query.
type storedTarget struct {
	repository, group, path, rawQuery string
}

func storedPullRequest(ctx context.Context, facts Facts, target storedTarget) ([]byte, bool, string, error) {
	if target.group != "pulls" {
		return nil, false, "", nil
	}
	number, err := strconv.Atoi(target.path[strings.LastIndexByte(target.path, '/')+1:])
	if err != nil {
		return nil, false, "", nil
	}
	pull, ok, err := facts.PullRequest(ctx, target.repository, number)
	if err != nil || !ok {
		return nil, false, "", err
	}
	return answerOf(pull)
}

func storedCheckRuns(ctx context.Context, facts Facts, target storedTarget) ([]byte, bool, string, error) {
	head, ok, revision, err := headOf(ctx, facts, target.repository, target.group)
	if err != nil || !ok {
		return nil, false, revision, err
	}
	return answerOf(checkRuns{CheckRuns: pageOf(head.CheckRuns, target.rawQuery)})
}

func storedWorkflowRuns(ctx context.Context, facts Facts, target storedTarget) ([]byte, bool, string, error) {
	query, err := url.ParseQuery(target.rawQuery)
	if err != nil {
		return nil, false, "", nil
	}
	head, ok, revision, err := headOf(ctx, facts, target.repository, query.Get(workflowRunsCommit))
	if err != nil || !ok {
		return nil, false, revision, err
	}
	return answerOf(workflowRuns{TotalCount: len(head.WorkflowRuns), WorkflowRuns: pageOf(head.WorkflowRuns, target.rawQuery)})
}

// pageOf is the page of items that GitHub's per_page and page parameters in rawQuery select: 30
// items a page where the query names no per_page (or 0), at most 100, and page 1 where it names no
// page (or 0). The query holds digits alone (pageQuery, workflowRunsQuery), so a number Atoi
// refuses is one too large for an int: such a per_page is 100, and such a page lies past the last
// item. A page past the last item is empty, and is written as an empty list.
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

func answerOf(answer any) ([]byte, bool, string, error) {
	body, err := json.Marshal(answer)
	if err != nil {
		return nil, false, "", err
	}
	return append(body, '\n'), true, "", nil
}
