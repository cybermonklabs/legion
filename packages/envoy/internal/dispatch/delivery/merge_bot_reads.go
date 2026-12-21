package delivery

// The reads of GitHub the merge bot makes of a pull-request head that left the merge queue
// (mergebot.GitHubReads, which mergebotgithub answers through these): the runs of the merge group
// it was held in, the pull request's head and merge, and the files its change touches. Each is a
// read: nothing here writes to GitHub.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// ListMergeGroupRuns lists the latest attempt of the required ci.yaml workflow's
// merge_group runs at headSHA. A caller may cache completed historical attempts
// and fetch only those it has not read with FetchMergeGroupAttempt.
func ListMergeGroupRuns(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo, headSHA string) ([]FetchedRun, error) {
	return readActionsItems(decodeWorkflowRunsPage, func(decode githubapp.ActionsPageDecode) error {
		return client.ListWorkflowRunsAtHead(ctx, owner, repo, "ci.yaml", "merge_group", headSHA, pageRetry(waits), decode)
	})
}

// MainRecordArtifact adds the publication time needed to bound a record's cutoff.
type MainRecordArtifact struct {
	FetchedArtifact
	CreatedAt time.Time
}

// ListMainRecordArtifacts keeps failed, incomplete and expired publications in
// the census; the consumer must compare their cutoffs before deciding permission.
func ListMainRecordArtifacts(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string) ([]MainRecordArtifact, error) {
	return readActionsItems(decodeMainRecordArtifactsPage, func(decode githubapp.ActionsPageDecode) error {
		return client.ListRepositoryArtifacts(ctx, owner, repo, "main-record", artifactsPageSize, pageRetry(waits), decode)
	})
}

func decodeMainRecordArtifactsPage(body []byte) ([]MainRecordArtifact, int, error) {
	var payload struct {
		Total     int `json:"total_count"`
		Artifacts []struct {
			ID        int64     `json:"id"`
			Name      string    `json:"name"`
			Size      int64     `json:"size_in_bytes"`
			Digest    string    `json:"digest"`
			Expired   bool      `json:"expired"`
			CreatedAt time.Time `json:"created_at"`
			Run       struct {
				ID int64 `json:"id"`
			} `json:"workflow_run"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, 0, err
	}
	artifacts := make([]MainRecordArtifact, len(payload.Artifacts))
	for i, a := range payload.Artifacts {
		artifacts[i] = MainRecordArtifact{FetchedArtifact: FetchedArtifact{ID: a.ID, Name: a.Name, SizeInBytes: a.Size, Digest: a.Digest, Expired: a.Expired, RunID: a.Run.ID}, CreatedAt: a.CreatedAt}
	}
	return artifacts, payload.Total, nil
}

// RecordProducer binds a publication to the code its workflow actually ran.
type RecordProducer struct {
	ID                                           int64
	Workflow, Branch, HeadRepository, Conclusion string
}

func FetchRecordProducer(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, run int64) (RecordProducer, error) {
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return RecordProducer{}, err
	}
	path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d", url.PathEscape(owner), url.PathEscape(repo), run)
	body, status, header, err := readGitHubPage(ctx, waits, client, token, path)
	if err != nil {
		return RecordProducer{}, err
	}
	if err := checkActionsAnswer(status, header, body, ErrRunNotFound); err != nil {
		return RecordProducer{}, err
	}
	var payload struct {
		ID             int64  `json:"id"`
		Path           string `json:"path"`
		Branch         string `json:"head_branch"`
		Conclusion     string `json:"conclusion"`
		HeadRepository struct {
			FullName string `json:"full_name"`
		} `json:"head_repository"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return RecordProducer{}, err
	}
	if payload.ID != run {
		return RecordProducer{}, fmt.Errorf("record producer answered another run")
	}
	return RecordProducer{ID: payload.ID, Workflow: payload.Path, Branch: payload.Branch, HeadRepository: payload.HeadRepository.FullName, Conclusion: payload.Conclusion}, nil
}

// ListRunsAt lists ci.yaml's runs of event at the exact commit.
func ListRunsAt(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo, event, headSHA string) ([]FetchedRun, error) {
	return readActionsItems(decodeWorkflowRunsPage, func(decode githubapp.ActionsPageDecode) error {
		return client.ListWorkflowRunsAtHead(ctx, owner, repo, "ci.yaml", event, headSHA, pageRetry(waits), decode)
	})
}

// FetchMergeGroupAttempt reads one historical attempt using the same decoding
// and response checks as FetchWorkflowRun.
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

// PullRequestEnd is what the merge bot reads of a pull request: the head and base branch GitHub
// holds now, whether it merged and when (nil where it did not), the commit its merge made ("" where
// it did not merge), and how many files its change touches, as GitHub counts them (changed_files).
type PullRequestEnd struct {
	Head         string
	Base         string
	BaseSHA      string
	Merged       bool
	Closed       bool
	MergedAt     *time.Time
	MergeCommit  string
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
	end := PullRequestEnd{Head: payload.Head.SHA, Base: payload.Base.Ref, BaseSHA: payload.Base.SHA, Merged: payload.Merged || payload.MergedAt != nil, Closed: payload.State == "closed", MergedAt: payload.MergedAt,
		ChangedFiles: payload.ChangedFiles}
	if end.Merged && payload.MergeCommitSHA != nil {
		end.MergeCommit = *payload.MergeCommitSHA
	}
	return end, nil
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
// the listing at most 3000. A page of 100 whose patches together pass the bound a page is read
// within is read again as pages of pullRequestFilesSmallPage.
const (
	pullRequestFilesPage      = 100
	pullRequestFilesSmallPage = 10
	PullRequestFilesMost      = 3000
)

// ListPullRequestFiles lists the files of pull request number of owner/repo, via GET
// /repos/{owner}/{repo}/pulls/{number}/files, following each next page GitHub names up to
// PullRequestFilesMost, the most GitHub lists, each page under a token of its own as every read of
// more than one page asks (readGitHubPage), and waiting between its tries on waits. Where a page of
// 100 passes githubapp.PullRequestFilesResponseLimit, it lists the files again from the first page,
// pullRequestFilesSmallPage to a page, keeping none of the first listing; a page of those that
// still passes the bound ends it with *githubapp.PullRequestFilesPageTooLargeError. A caller tells
// a list GitHub cut short from the pull request's ChangedFiles.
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
