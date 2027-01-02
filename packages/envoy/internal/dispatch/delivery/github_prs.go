package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// ErrPullRequestNotFound is a 404 or 410 from GitHub fetching a specific pull request: the pull
// request or its repository no longer exists, or no longer reaches this token.
var ErrPullRequestNotFound = errors.New("pull request not found or gone")

type githubLabel struct {
	Name string `json:"name"`
}

type githubUser struct {
	Login string `json:"login"`
}

type pullRequestPayload struct {
	ID             int64      `json:"id"`
	Number         int        `json:"number"`
	Title          string     `json:"title"`
	HTMLURL        string     `json:"html_url"`
	User           githubUser `json:"user"`
	Body           string     `json:"body"`
	State          string     `json:"state"`
	Merged         bool       `json:"merged"`
	UpdatedAt      *time.Time `json:"updated_at"`
	MergedAt       *time.Time `json:"merged_at"`
	MergeCommitSHA *string    `json:"merge_commit_sha"`
	ChangedFiles   int        `json:"changed_files"`
	Commits        int        `json:"commits"`
	Locked         bool       `json:"locked"`
	Head           struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			ID       int64  `json:"id"`
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			ID       int64  `json:"id"`
			Archived bool   `json:"archived"`
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"base"`

	headRepositoryDeleted bool
}

func (p *pullRequestPayload) UnmarshalJSON(data []byte) error {
	type pullResponse pullRequestPayload
	var response pullResponse
	if err := json.Unmarshal(data, &response); err != nil {
		return err
	}
	*p = pullRequestPayload(response)
	if p.Head.Repo != nil {
		return nil
	}
	var source struct {
		Head struct {
			Repo json.RawMessage `json:"repo"`
		} `json:"head"`
	}
	if err := json.Unmarshal(data, &source); err != nil {
		return err
	}
	p.headRepositoryDeleted = string(source.Head.Repo) == "null"
	return nil
}

// ReadBoundPullHead reads the current head of the same GitHub pull and source repository that the task bound.
func (a *Attributor) ReadBoundPullHead(ctx context.Context, client *githubapp.Client, repository string, number int, repositoryID, pullID int64) (string, error) {
	owner, repo, err := refs.SplitGitHubRepo(repository)
	if err != nil {
		return "", err
	}
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return "", err
	}
	pull, err := fetchPullRequestPayload(ctx, a.waits, client, token, owner, repo, number)
	if err != nil {
		return "", err
	}
	if pull.Number != number || pull.Base.Repo.ID <= 0 || pull.ID <= 0 {
		return "", fmt.Errorf("GitHub did not identify the requested pull %s#%d", repository, number)
	}
	if pull.Base.Repo.ID != repositoryID || pull.ID != pullID || pull.Head.Repo == nil ||
		pull.Head.Repo.ID != repositoryID || !commitid.Valid(pull.Head.SHA) || commitid.Zero(pull.Head.SHA) {
		return "", fmt.Errorf("GitHub did not verify the head of the original pull %s#%d", repository, number)
	}
	return pull.Head.SHA, nil
}

func fetchPullRequestPayload(ctx context.Context, waits pageClock, client *githubapp.Client, token, owner, repo string, number int) (pullRequestPayload, error) {
	pullPath := fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(owner), url.PathEscape(repo), number)
	body, status, header, err := readGitHubPage(ctx, waits, client, token, pullPath)
	if err != nil {
		return pullRequestPayload{}, fmt.Errorf("fetch %s/%s PR #%d: %w", owner, repo, number, err)
	}
	if status == http.StatusNotFound || status == http.StatusGone {
		return pullRequestPayload{}, fmt.Errorf("fetch %s/%s PR #%d: %w: %w", owner, repo, number, ErrPullRequestNotFound, &githubapp.StatusError{Status: status, Body: string(body)})
	}
	if err := githubapp.CheckRepositoryResponse(status, header, body, owner+"/"+repo, pullPath); err != nil {
		if errors.Is(err, githubapp.ErrRepositoryUnreadable) {
			err = fmt.Errorf("%w: %w", err, &githubapp.StatusError{Status: status, Body: string(body)})
		}
		return pullRequestPayload{}, fmt.Errorf("fetch %s/%s PR #%d: %w", owner, repo, number, err)
	}
	var payload pullRequestPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return pullRequestPayload{}, fmt.Errorf("decode %s/%s PR #%d: %w", owner, repo, number, err)
	}
	return payload, nil
}

func fetchRepositoryParent(ctx context.Context, waits pageClock, client *githubapp.Client, token, owner, repo string) (string, error) {
	repoPath := fmt.Sprintf("/repos/%s/%s", url.PathEscape(owner), url.PathEscape(repo))
	body, status, header, err := readGitHubPage(ctx, waits, client, token, repoPath)
	if err == nil {
		err = githubapp.CheckRepositoryResponse(status, header, body, owner+"/"+repo, repoPath)
	}
	if err != nil {
		return "", fmt.Errorf("read the parent of %s/%s: %w", owner, repo, err)
	}
	var answer struct {
		Parent *struct {
			FullName string `json:"full_name"`
		} `json:"parent"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return "", fmt.Errorf("decode the repository %s/%s: %w", owner, repo, err)
	}
	if answer.Parent == nil {
		return "", nil
	}
	return answer.Parent.FullName, nil
}

func forkParentOf(ctx context.Context, waits pageClock, client *githubapp.Client, token, owner, repo string, parents map[string]string) (string, error) {
	key := strings.ToLower(owner + "/" + repo)
	if parent, read := parents[key]; read {
		return parent, nil
	}
	parent, err := fetchRepositoryParent(ctx, waits, client, token, owner, repo)
	if err != nil {
		return "", err
	}
	parents[key] = parent
	return parent, nil
}

const commitPullPages = 10

func fetchCommitPullPayloads(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo, sha string) ([]pullRequestPayload, error) {
	var payloads []pullRequestPayload
	err := client.ListCommitPullRequests(ctx, owner, repo, sha, commitPullPages, pageRetry(waits), func(body []byte) error {
		var page []pullRequestPayload
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		payloads = appendPage(payloads, page)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return payloads, nil
}

func labelNames(labels []githubLabel) []string {
	names := make([]string, len(labels))
	for i, label := range labels {
		names[i] = label.Name
	}
	return names
}
