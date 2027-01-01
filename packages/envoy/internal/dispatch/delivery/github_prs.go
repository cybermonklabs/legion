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

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ErrPullRequestNotFound is a 404 or 410 from GitHub fetching a specific pull request: the pull
// request or its repository no longer exists, or no longer reaches this token. The reconcile takes
// it as permanent, unlike every other FetchPullRequest failure (a transient 5xx, a rate limit) --
// reconcile.completePartialPullRequest marks the row unfetchable rather than retrying it forever.
// The work of an event is kept instead (fateOf), since the token can reach the pull request again.
var ErrPullRequestNotFound = errors.New("pull request not found or gone")

// errAnotherPullRequest is an answer whose pull request id is not the one the head row holds:
// GitHub serves another pull request at the number (the repository made again under its old name,
// and the number reached again). fetchAttributionFacts answers it where the row held that id when
// the read began, and StoreAttributionInputs where another write stored it during the read. It
// takes the gone path; a refresh of stored inputs then stores the row's own inputs back
// (storeReplacedAttributionInputs), since every later read would find the other pull request again.
var errAnotherPullRequest = fmt.Errorf("%w: GitHub serves another pull request at the number", ErrPullRequestNotFound)

// FetchedPullRequest is one pull request's GitHub facts: everything RawPullRequest needs for the
// population/task-label decision, plus everything model.DeliveryPullRequest needs once a PR is
// known to belong to the population.
type FetchedPullRequest struct {
	Number         int
	Title          string
	URL            string
	Author         string
	Labels         []string
	CreatedAt      time.Time
	UpdatedAt      *time.Time
	MergedAt       *time.Time
	MergeCommitSHA *string
	Additions      *int
	Deletions      *int
	Body           string
	HeadRef        string
	HeadRepo       string
	HeadRepoID     int64
	FirstCommitAt  *time.Time
	headBefore     *storedHead
	// pullID is GitHub's id of the pull request it answered (pull_request.id), so a completion can
	// tell another pull request at the number from the one the head row holds.
	pullID int64
}

type githubLabel struct {
	Name string `json:"name"`
}

type githubUser struct {
	Login string `json:"login"`
}

type pullRequestPayload struct {
	ID             int64         `json:"id"`
	Number         int           `json:"number"`
	Title          string        `json:"title"`
	HTMLURL        string        `json:"html_url"`
	User           githubUser    `json:"user"`
	Labels         []githubLabel `json:"labels"`
	Body           string        `json:"body"`
	State          string        `json:"state"`
	Merged         bool          `json:"merged"`
	CreatedAt      time.Time     `json:"created_at"`
	UpdatedAt      *time.Time    `json:"updated_at"`
	MergedAt       *time.Time    `json:"merged_at"`
	MergeCommitSHA *string       `json:"merge_commit_sha"`
	Additions      int           `json:"additions"`
	Deletions      int           `json:"deletions"`
	ChangedFiles   int           `json:"changed_files"`
	Locked         bool          `json:"locked"`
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

type commitPayload struct {
	SHA    string `json:"sha"`
	Commit struct {
		Author *struct {
			Date time.Time `json:"date"`
		} `json:"author"`
		Committer *struct {
			Date time.Time `json:"date"`
		} `json:"committer"`
	} `json:"commit"`
}

// FetchPullRequest fetches one pull request's complete facts: GET
// /repos/{owner}/{repo}/pulls/{number} for everything but the first commit, then GET
// /repos/{owner}/{repo}/pulls/{number}/commits?per_page=1 for FirstCommitAt (the first page's
// first element's commit.author.date, or commit.committer.date when GitHub reports no author for
// that commit). Mints its own token via client.RepositoryToken(ctx, owner, repo). A merged pull
// request cannot have zero commits, but an empty or malformed commits answer is reported as an
// error rather than indexed into, and every GitHub call error is wrapped with which call failed
// and for which pull request. Both reads wait between their tries on waits (readGitHubPage).
func FetchPullRequest(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, number int) (FetchedPullRequest, error) {
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return FetchedPullRequest{}, fmt.Errorf("mint installation token for %s/%s PR #%d: %w", owner, repo, number, err)
	}
	payload, err := fetchPullRequestPayload(ctx, waits, client, token, owner, repo, number)
	if err != nil {
		return FetchedPullRequest{}, err
	}
	commitsPath := fmt.Sprintf("/repos/%s/%s/pulls/%d/commits?per_page=1", url.PathEscape(owner), url.PathEscape(repo), number)
	commitsBody, commitsStatus, commitsHeader, err := readGitHubPage(ctx, waits, client, token, commitsPath)
	if err != nil {
		return FetchedPullRequest{}, fmt.Errorf("fetch first commit of %s/%s PR #%d: %w", owner, repo, number, err)
	}
	if err := githubapp.CheckResponse(commitsStatus, commitsHeader, commitsBody); err != nil {
		return FetchedPullRequest{}, fmt.Errorf("fetch first commit of %s/%s PR #%d: %w", owner, repo, number, err)
	}
	var commits []commitPayload
	if err := json.Unmarshal(commitsBody, &commits); err != nil {
		return FetchedPullRequest{}, fmt.Errorf("decode first commit of %s/%s PR #%d: %w", owner, repo, number, err)
	}
	if len(commits) == 0 {
		return FetchedPullRequest{}, fmt.Errorf("fetch first commit of %s/%s PR #%d: GitHub answered no commits for a pull request", owner, repo, number)
	}
	firstCommitAt, err := commitDate(commits[0])
	if err != nil {
		return FetchedPullRequest{}, fmt.Errorf("fetch first commit of %s/%s PR #%d: %w", owner, repo, number, err)
	}

	additions := payload.Additions
	deletions := payload.Deletions
	var headRepoID int64
	if payload.Head.Repo != nil {
		headRepoID = payload.Head.Repo.ID
	}
	return FetchedPullRequest{
		Number:         payload.Number,
		Title:          payload.Title,
		URL:            payload.HTMLURL,
		Author:         payload.User.Login,
		Labels:         labelNames(payload.Labels),
		CreatedAt:      payload.CreatedAt,
		UpdatedAt:      payload.UpdatedAt,
		MergedAt:       payload.MergedAt,
		MergeCommitSHA: payload.MergeCommitSHA,
		Additions:      &additions,
		Deletions:      &deletions,
		Body:           payload.Body,
		HeadRef:        payload.Head.Ref,
		HeadRepo:       headRepositoryOf(payload, owner+"/"+repo),
		HeadRepoID:     headRepoID,
		FirstCommitAt:  &firstCommitAt,
		pullID:         payload.ID,
	}, nil
}

func fetchCompletingPullRequest(ctx context.Context, waits pageClock, pool *store.Pool, client *githubapp.Client, owner, repo, key string, number int) (FetchedPullRequest, error) {
	var head storedHead
	if err := pool.QueryRow(ctx, `
		select pull_request_head_repository('', s.head_repo, s.read_via), `+storedHeadIdentityID("s")+`,
			coalesce(s.head_repository_refused_id, 0)
		from (select $1::text as repo, $2::int as number) pr
		`+followedHeadJoin("pr")+`
		left join pull_request_heads s on s.repo = h.repo and s.number = pr.number`, key, number).
		Scan(&head.name, &head.id, &head.refusedID); err != nil {
		return FetchedPullRequest{}, fmt.Errorf("read the head of %s#%d before completion: %w", key, number, err)
	}
	fetched, err := FetchPullRequest(ctx, waits, client, owner, repo, number)
	fetched.headBefore = &head
	return fetched, err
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

func fetchAttributionFacts(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo, repoFull string, number int, pullID int64) (attributionFacts, pullRequestPayload, int, error) {
	tokenSource := func() (string, error) { return client.RepositoryToken(ctx, owner, repo) }
	token, err := tokenSource()
	if err != nil {
		return attributionFacts{}, pullRequestPayload{}, 0, fmt.Errorf("mint installation token for %s PR #%d: %w", repoFull, number, err)
	}
	payload, err := fetchPullRequestPayload(ctx, waits, client, token, owner, repo, number)
	if err != nil {
		return attributionFacts{}, pullRequestPayload{}, 1, err
	}
	if differentPullRequestIDs(payload.ID, pullID) {
		return attributionFacts{}, pullRequestPayload{}, 1, errAnotherPullRequest
	}
	list, err := fetchCommitList(ctx, waits, client, tokenSource, owner, repo, number)
	if err != nil {
		return attributionFacts{}, pullRequestPayload{}, 1 + list.Pages, err
	}
	facts := payloadFacts(repoFull, payload)
	facts.CommitMessages = list.Messages
	return facts, payload, 1 + list.Pages, nil
}

func commitDate(c commitPayload) (time.Time, error) {
	if c.Commit.Author != nil {
		return c.Commit.Author.Date, nil
	}
	if c.Commit.Committer != nil {
		return c.Commit.Committer.Date, nil
	}
	return time.Time{}, fmt.Errorf("commit %s carries neither an author nor a committer date", c.SHA)
}

func labelNames(labels []githubLabel) []string {
	names := make([]string, len(labels))
	for i, label := range labels {
		names[i] = label.Name
	}
	return names
}
