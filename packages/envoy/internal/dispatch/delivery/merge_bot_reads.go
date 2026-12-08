package delivery

// The reads of GitHub the merge bot makes of a pull-request head that left the merge queue
// (mergebot.GitHubReads, which mergebotgithub answers through these): the runs of the merge group
// it was held in, the pull request's head and merge, and the files its change touches. Each is a
// read: nothing here writes to GitHub.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// ListMergeGroupRuns lists the required ci.yaml workflow's merge_group runs at headSHA,
// via GET /repos/{owner}/{repo}/actions/workflows/ci.yaml/runs?event=merge_group&head_sha=,
// every page, read whole (readRunPages), at the run listing's page size (workflowRunsPageSize). A
// merge group GitHub ran nothing for answers none. Each page waits between its tries on waits.
func ListMergeGroupRuns(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo, headSHA string) ([]FetchedRun, error) {
	path := fmt.Sprintf("/repos/%s/%s/actions/workflows/ci.yaml/runs?event=merge_group&head_sha=%s&", url.PathEscape(owner), url.PathEscape(repo), url.QueryEscape(headSHA))
	what := fmt.Sprintf("merge group runs of %s/%s at %s", owner, repo, headSHA)
	runs, err := readRunPages(ctx, waits, client, owner, repo, what, path, workflowRunsPageSize, true, decodeWorkflowRunsPage)
	if err != nil {
		return nil, err
	}
	// GitHub lists only the newest attempt of a run. Read older attempts too,
	// otherwise a successful rerun would erase the failed run's cause record.
	for _, run := range runs {
		if run.RunAttempt == nil {
			continue
		}
		for attempt := 1; attempt < *run.RunAttempt; attempt++ {
			earlier, err := fetchMergeGroupAttempt(ctx, waits, client, owner, repo, run.RunID, attempt)
			if err != nil {
				return nil, err
			}
			if earlier.HeadSHA != headSHA {
				return nil, fmt.Errorf("merge-group run %d attempt %d is at another head", run.RunID, attempt)
			}
			runs = append(runs, earlier)
		}
	}
	return runs, nil
}

// fetchMergeGroupAttempt reads one historical attempt using the same decoding
// and response checks as FetchWorkflowRun.
func fetchMergeGroupAttempt(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, run int64, attempt int) (FetchedRun, error) {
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

// decodeWorkflowRunsPage decodes one page of a run listing: its runs, and how many the listing has
// in all.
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

// PullRequestEnd is what the merge bot reads of a pull request whose head left the merge queue:
// the head GitHub holds now, whether it merged and when (nil where it did not), and how many files
// its change touches, as GitHub counts them (changed_files).
type PullRequestEnd struct {
	Head         string
	Merged       bool
	MergedAt     *time.Time
	ChangedFiles int
}

// FetchPullRequestEnd reads pull request number of owner/repo (GET
// /repos/{owner}/{repo}/pulls/{number}, fetchPullRequestPayload, whose refusals it answers) under a
// token of its own, waiting between its tries on waits.
func FetchPullRequestEnd(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, number int) (PullRequestEnd, error) {
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return PullRequestEnd{}, fmt.Errorf("mint installation token for %s/%s PR #%d: %w", owner, repo, number, err)
	}
	payload, err := fetchPullRequestPayload(ctx, waits, client, token, owner, repo, number)
	if err != nil {
		return PullRequestEnd{}, err
	}
	return PullRequestEnd{Head: payload.Head.SHA, Merged: payload.Merged || payload.MergedAt != nil, MergedAt: payload.MergedAt,
		ChangedFiles: payload.ChangedFiles}, nil
}

// PullRequestFile is one file of a pull request's change, as GitHub lists it: its path, its status
// (added, removed, modified, renamed, copied, changed or unchanged) and, for a renamed file, the
// path it had.
type PullRequestFile struct {
	Filename         string `json:"filename"`
	Status           string `json:"status"`
	PreviousFilename string `json:"previous_filename"`
}

// The bounds of GitHub's listing of a pull request's files: a page holds at most 100 files, and
// the listing at most 3000.
const (
	pullRequestFilesPage = 100
	PullRequestFilesMost = 3000
)

// ListPullRequestFiles lists the files of pull request number of owner/repo, via GET
// /repos/{owner}/{repo}/pulls/{number}/files, page by page until a page holds fewer than its size
// or the listing holds PullRequestFilesMost, the most GitHub lists, each page under a token of its
// own as every read of more than one page asks (readGitHubPage), and waiting between its tries on
// waits. A caller tells a list GitHub cut short from the pull request's ChangedFiles.
func ListPullRequestFiles(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, number int) ([]PullRequestFile, error) {
	var files []PullRequestFile
	for page := 1; len(files) < PullRequestFilesMost; page++ {
		token, err := client.RepositoryToken(ctx, owner, repo)
		if err != nil {
			return nil, fmt.Errorf("mint installation token for the files of %s/%s PR #%d (page %d): %w", owner, repo, number, page, err)
		}
		path := fmt.Sprintf("/repos/%s/%s/pulls/%d/files?per_page=%d&page=%d", url.PathEscape(owner), url.PathEscape(repo), number, pullRequestFilesPage, page)
		body, status, header, err := readGitHubPage(ctx, waits, client, token, path)
		if err != nil {
			return nil, fmt.Errorf("list the files of %s/%s PR #%d (page %d, %s): %w", owner, repo, number, page, pageAttemptsNote(), err)
		}
		if err := githubapp.CheckRepositoryResponse(status, header, body, owner+"/"+repo, path); err != nil {
			return nil, fmt.Errorf("list the files of %s/%s PR #%d (page %d): %w", owner, repo, number, page, err)
		}
		var listed []PullRequestFile
		if err := json.Unmarshal(body, &listed); err != nil {
			return nil, fmt.Errorf("decode the files of %s/%s PR #%d (page %d): %w", owner, repo, number, page, err)
		}
		files = append(files, listed...)
		if len(listed) < pullRequestFilesPage {
			break
		}
	}
	return files, nil
}
