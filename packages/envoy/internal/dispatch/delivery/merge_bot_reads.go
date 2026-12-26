package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

func ListMergeGroupRuns(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo, headSHA string) ([]FetchedRun, error) {
	return readActionsItems(decodeWorkflowRunsPage, func(decode githubapp.ActionsPageDecode) error {
		return client.ListWorkflowRunsAtHead(ctx, owner, repo, "ci.yaml", "merge_group", headSHA, pageRetry(waits), decode)
	})
}

func ListRunsAt(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo, event, headSHA string) ([]FetchedRun, error) {
	return readActionsItems(decodeWorkflowRunsPage, func(decode githubapp.ActionsPageDecode) error {
		return client.ListWorkflowRunsAtHead(ctx, owner, repo, "ci.yaml", event, headSHA, pageRetry(waits), decode)
	})
}

func FetchMergeGroupAttempt(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, run int64, attempt int) (FetchedRun, error) {
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return FetchedRun{}, err
	}
	path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d/attempts/%d", url.PathEscape(owner), url.PathEscape(repo), run, attempt)
	body, status, header, err := readGitHubPage(ctx, waits, client, token, path)
	if err != nil {
		return FetchedRun{}, err
	}
	if err := checkActionsAnswer(status, header, body, ErrRunNotFound); err != nil {
		return FetchedRun{}, fmt.Errorf("fetch run %d attempt %d: %w", run, attempt, err)
	}
	var item workflowRunItem
	if err := json.Unmarshal(body, &item); err != nil {
		return FetchedRun{}, err
	}
	if item.ID != run || item.RunAttempt == nil || *item.RunAttempt != attempt {
		return FetchedRun{}, fmt.Errorf("run %d attempt %d answered another run or attempt", run, attempt)
	}
	return fetchedRunFromItem(item), nil
}

func decodeWorkflowRunsPage(body []byte) ([]FetchedRun, int, error) {
	var payload workflowRunsPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, 0, err
	}
	runs := make([]FetchedRun, len(payload.WorkflowRuns))
	for i, item := range payload.WorkflowRuns {
		runs[i] = fetchedRunFromItem(item)
	}
	return runs, payload.TotalCount, nil
}

type PullRequestEnd struct {
	Head         string
	Base         string
	Merged       bool
	Closed       bool
	MergedAt     *time.Time
	MergeCommit  string
	ChangedFiles int
}

func FetchPullRequestEnd(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, number int) (PullRequestEnd, error) {
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return PullRequestEnd{}, fmt.Errorf("mint installation token for %s/%s PR #%d: %w", owner, repo, number, err)
	}
	payload, err := fetchPullRequestPayload(ctx, waits, client, token, owner, repo, number)
	if err != nil {
		return PullRequestEnd{}, err
	}
	end := PullRequestEnd{Head: payload.Head.SHA, Base: payload.Base.Ref, Merged: payload.Merged || payload.MergedAt != nil, Closed: payload.State == "closed", MergedAt: payload.MergedAt,
		ChangedFiles: payload.ChangedFiles}
	if end.Merged && payload.MergeCommitSHA != nil {
		end.MergeCommit = *payload.MergeCommitSHA
	}
	return end, nil
}

type PullRequestFile struct {
	Filename         string `json:"filename"`
	Status           string `json:"status"`
	PreviousFilename string `json:"previous_filename"`
}

const (
	pullRequestFilesPage      = 100
	pullRequestFilesSmallPage = 10
	PullRequestFilesMost      = 3000
)

func ListPullRequestFiles(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, number int) ([]PullRequestFile, error) {
	files, err := listPullRequestFiles(ctx, waits, client, owner, repo, number, pullRequestFilesPage)
	var tooLarge *githubapp.PullRequestFilesPageTooLargeError
	if errors.As(err, &tooLarge) {
		files, err = listPullRequestFiles(ctx, waits, client, owner, repo, number, pullRequestFilesSmallPage)
	}
	return files, err
}

func listPullRequestFiles(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, number, perPage int) ([]PullRequestFile, error) {
	var files []PullRequestFile
	err := client.ListPullRequestFiles(ctx, owner, repo, number, perPage, PullRequestFilesMost/perPage, pageRetry(waits), func(body []byte) error {
		var listed []PullRequestFile
		if err := json.Unmarshal(body, &listed); err != nil {
			return err
		}
		files = append(files, listed...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}
