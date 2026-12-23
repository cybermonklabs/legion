package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

var ErrPullRequestNotFound = errors.New("pull request not found or gone")

type FetchedPullRequest struct {
	Number         int
	Title          string
	URL            string
	Author         string
	Labels         []string
	CreatedAt      time.Time
	MergedAt       *time.Time
	MergeCommitSHA *string
	Additions      *int
	Deletions      *int
	Body           string
	HeadRef        string
	HeadRepo       string
	FirstCommitAt  *time.Time
}

type githubLabel struct {
	Name string `json:"name"`
}

type githubUser struct {
	Login string `json:"login"`
}

type pullRequestPayload struct {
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
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		Repo struct {
			Archived bool   `json:"archived"`
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"base"`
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
	return FetchedPullRequest{
		Number:         payload.Number,
		Title:          payload.Title,
		URL:            payload.HTMLURL,
		Author:         payload.User.Login,
		Labels:         labelNames(payload.Labels),
		CreatedAt:      payload.CreatedAt,
		MergedAt:       payload.MergedAt,
		MergeCommitSHA: payload.MergeCommitSHA,
		Additions:      &additions,
		Deletions:      &deletions,
		Body:           payload.Body,
		HeadRef:        payload.Head.Ref,
		HeadRepo:       headRepositoryOf(payload, owner+"/"+repo),
		FirstCommitAt:  &firstCommitAt,
	}, nil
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

func fetchAttributionFacts(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo, repoFull string, number int) (attributionFacts, string, int, error) {
	tokenSource := func() (string, error) { return client.RepositoryToken(ctx, owner, repo) }
	token, err := tokenSource()
	if err != nil {
		return attributionFacts{}, "", 0, fmt.Errorf("mint installation token for %s PR #%d: %w", repoFull, number, err)
	}
	payload, err := fetchPullRequestPayload(ctx, waits, client, token, owner, repo, number)
	if err != nil {
		return attributionFacts{}, "", 1, err
	}
	messages, pages, err := fetchCommitMessagesWithToken(ctx, waits, client, tokenSource, owner, repo, number)
	if err != nil {
		return attributionFacts{}, "", 1 + pages, err
	}
	facts := payloadFacts(repoFull, payload)
	facts.CommitMessages = messages
	return facts, headRepositoryOf(payload, repoFull), 1 + pages, nil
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

type searchPullRequestsResponse struct {
	Data struct {
		Search struct {
			IssueCount int                     `json:"issueCount"`
			PageInfo   searchPullRequestsPage  `json:"pageInfo"`
			Nodes      []searchPullRequestNode `json:"nodes"`
		} `json:"search"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

type searchPullRequestsPage struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type searchPullRequestNode struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Author *struct {
		Login    string `json:"login"`
		Typename string `json:"__typename"`
	} `json:"author"`
	Labels *struct {
		Nodes []githubLabel `json:"nodes"`
	} `json:"labels"`
	CreatedAt time.Time  `json:"createdAt"`
	MergedAt  *time.Time `json:"mergedAt"`
}

func fetchedPullRequestFromSearchNode(node searchPullRequestNode) FetchedPullRequest {
	pr := FetchedPullRequest{
		Number: node.Number, Title: node.Title, URL: node.URL,
		CreatedAt: node.CreatedAt, MergedAt: node.MergedAt,
	}
	if node.Author != nil {
		pr.Author = node.Author.Login
		if node.Author.Typename == "Bot" {
			pr.Author += "[bot]"
		}
	}
	if node.Labels != nil {
		pr.Labels = labelNames(node.Labels.Nodes)
	}
	return pr
}

func SearchMergedPullRequests(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, authors []string, since, until time.Time) ([]FetchedPullRequest, error) {
	token := func() (string, error) { return client.RepositoryToken(ctx, owner, repo) }
	var found []FetchedPullRequest
	err := searchMergedPullRequests(ctx, waits, client, token, []string{owner + "/" + repo}, authors, since, until,
		func(_ time.Time, prs []FetchedPullRequest) error {
			found = append(found, prs...)
			return nil
		})
	if err != nil {
		return nil, err
	}
	return found, nil
}

const installationSearchConcurrency = 8

func SearchMergedPullRequestsAcrossInstallation(
	ctx context.Context,
	waits pageClock,
	client *githubapp.Client,
	authors []string,
	since func(installationID int64) (time.Time, error),
	until time.Time,
	listed func(installations []githubapp.Installation),
	visit func(installation githubapp.Installation, windowUntil time.Time, prs []FetchedPullRequest) error,
) error {
	installations, err := client.ListInstallations(ctx)
	if err != nil {
		return fmt.Errorf("list installations for merged-PR search: %w", err)
	}
	if len(installations) == 0 {
		return errors.New("merged-PR search: the App has no installations")
	}
	if listed != nil {
		listed(installations)
	}

	var mu sync.Mutex
	var failures []string
	fanErr := boundedFanOut(ctx, installationSearchConcurrency, installations, func(ctx context.Context, installation githubapp.Installation) error {
		if !installation.Live() {
			return nil
		}
		windowStart, err := since(installation.ID)
		if err != nil {
			mu.Lock()
			failures = append(failures, fmt.Sprintf("installation %d (%s): %s", installation.ID, installation.AccountLogin, err))
			mu.Unlock()
			return nil
		}
		err = searchOneInstallation(ctx, waits, client, installation, authors, windowStart, until,
			func(windowUntil time.Time, prs []FetchedPullRequest) error {
				return visit(installation, windowUntil, prs)
			})
		if err != nil {
			if limited, ok := githubapp.AsRateLimit(err); ok {
				return limited
			}
			mu.Lock()
			failures = append(failures, fmt.Sprintf("installation %d (%s): %s", installation.ID, installation.AccountLogin, err))
			mu.Unlock()
		}
		return nil
	})
	if fanErr != nil {
		return fmt.Errorf("rate-limited searching installations: %w", fanErr)
	}
	if len(failures) > 0 {
		return fmt.Errorf("%d of %d installations failed: %s", len(failures), len(installations), strings.Join(failures, "; "))
	}
	return nil
}

func searchOneInstallation(ctx context.Context, waits pageClock, client *githubapp.Client, installation githubapp.Installation, authors []string, since, until time.Time, visit func(time.Time, []FetchedPullRequest) error) error {
	repos, err := client.ListInstallationRepositoriesByID(ctx, installation.ID)
	if err != nil {
		return fmt.Errorf("list repositories: %w", err)
	}
	if len(repos) == 0 {
		return nil
	}
	token := func() (string, error) { return client.Token(ctx, installation.ID) }
	return searchMergedPullRequests(ctx, waits, client, token, repos, authors, since, until, visit)
}

const searchMergedPullRequestsWindow = githubResultCap

const searchQueryRepositories = 2000

type mergedSearch struct {
	query, cursor string
	listed, total int
	started, done bool
}

func searchMergedPullRequests(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), repos, authors []string, since, until time.Time, visit func(time.Time, []FetchedPullRequest) error) error {
	scope := searchScopeLabel(repos)
	newFetcher := func(since, until time.Time) func() ([]FetchedPullRequest, int, error) {
		searches := make([]mergedSearch, 0, (len(repos)+searchQueryRepositories-1)/searchQueryRepositories)
		for part := range slices.Chunk(repos, searchQueryRepositories) {
			searches = append(searches, mergedSearch{query: mergedPullRequestQuery(part, authors, since, until)})
		}
		page := func(i int) ([]FetchedPullRequest, error) {
			search := &searches[i]
			current, err := token()
			if err != nil {
				return nil, fmt.Errorf("page after %q: mint installation token: %w", search.cursor, err)
			}
			result, err := fetchSearchPage(ctx, waits, client, current, search.query, search.cursor)
			if err != nil {
				if len(searches) > 1 {
					err = fmt.Errorf("query %d of %d: %w", i+1, len(searches), err)
				}
				return nil, err
			}
			if !search.started {
				search.started, search.total = true, result.issueCount
			}
			search.cursor = result.endCursor
			search.listed += len(result.items)
			search.done = len(result.items) == 0 || search.listed >= search.total
			return result.items, nil
		}
		begun := false
		return func() ([]FetchedPullRequest, int, error) {
			if !begun {
				begun = true
				var items []FetchedPullRequest
				total := 0
				for i := range searches {
					found, err := page(i)
					if err != nil {
						return nil, 0, err
					}
					items = appendPage(items, found)
					total += searches[i].total
				}
				return items, total, nil
			}
			for i := range searches {
				if searches[i].done {
					continue
				}
				if found, err := page(i); err != nil || len(found) > 0 {
					return found, 0, err
				}
			}
			return nil, 0, nil
		}
	}
	return walkWindowed(since, until, "search merged PRs for "+scope, searchMergedPullRequestsWindow, newFetcher, visit)
}

func searchScopeLabel(repos []string) string {
	if len(repos) == 1 {
		return repos[0]
	}
	return fmt.Sprintf("%d installation repositories", len(repos))
}

func mergedPullRequestQuery(repos, authors []string, since, until time.Time) string {
	var b strings.Builder
	for _, repo := range repos {
		fmt.Fprintf(&b, "repo:%s ", repo)
	}
	fmt.Fprintf(&b, "is:pr is:merged merged:%s..%s", since.UTC().Format(time.RFC3339), until.UTC().Format(time.RFC3339))
	for _, author := range authors {
		fmt.Fprintf(&b, " author:%s", author)
	}
	return b.String()
}

const searchPullRequestsQuery = `query($q: String!, $after: String) {
  search(query: $q, type: ISSUE, first: 100, after: $after) {
    issueCount
    pageInfo { hasNextPage endCursor }
    nodes {
      ... on PullRequest {
        number
        title
        url
        author { login __typename }
        createdAt
        mergedAt
        labels(first: 20) { nodes { name } }
      }
    }
  }
}`

type searchPage struct {
	items      []FetchedPullRequest
	endCursor  string
	issueCount int
}

func fetchSearchPage(ctx context.Context, waits pageClock, client *githubapp.Client, token, query, after string) (searchPage, error) {
	var variables map[string]any
	if after == "" {
		variables = map[string]any{"q": query, "after": nil}
	} else {
		variables = map[string]any{"q": query, "after": after}
	}
	body, status, header, err := queryGitHubPage(ctx, waits, client, token, searchPullRequestsQuery, variables)
	if err != nil {
		return searchPage{}, fmt.Errorf("page after %q: %w", after, err)
	}
	if err := githubapp.CheckResponse(status, header, body); err != nil {
		return searchPage{}, fmt.Errorf("page after %q: %w", after, err)
	}
	var response searchPullRequestsResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return searchPage{}, fmt.Errorf("decode page after %q: %w", after, err)
	}
	if len(response.Errors) > 0 {
		return searchPage{}, fmt.Errorf("page after %q: %s", after, response.Errors[0].Message)
	}
	items := make([]FetchedPullRequest, 0, len(response.Data.Search.Nodes))
	for _, node := range response.Data.Search.Nodes {
		if node.Number == 0 {
			continue
		}
		items = append(items, fetchedPullRequestFromSearchNode(node))
	}
	return searchPage{
		items:      items,
		endCursor:  response.Data.Search.PageInfo.EndCursor,
		issueCount: response.Data.Search.IssueCount,
	}, nil
}
