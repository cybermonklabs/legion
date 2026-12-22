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
)

// ErrPullRequestNotFound is a 404 or 410 from GitHub fetching a specific pull request: the pull
// request or its repository no longer exists, or no longer reaches this token. A permanent
// condition, unlike every other FetchPullRequest failure (a transient 5xx, a rate limit) --
// reconcile.completePartialPullRequest marks the row unfetchable rather than retrying it forever.
var ErrPullRequestNotFound = errors.New("pull request not found or gone")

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
	MergedAt       *time.Time // nil if the pull request has not actually merged
	MergeCommitSHA *string
	Additions      *int
	Deletions      *int
	Body           string // for issue attribution
	HeadRef        string // the head branch's name, for issue attribution; empty on a search result
	// HeadRepo is the repository GitHub names for the head branch, "" where it names none (a
	// deleted fork) and on a search result, which reads no head: the attribution holds a fork's
	// head to nobody by it (AttributionInputs.HeadRepo).
	HeadRepo      string
	FirstCommitAt *time.Time
}

type githubLabel struct {
	Name string `json:"name"`
}

type githubUser struct {
	Login string `json:"login"`
}

// pullRequestPayload is a pull request as GitHub's REST API answers it, limited to the fields
// FetchPullRequest and the pull request head reader (pull_request_heads.go) read:
// GET /repos/{owner}/{repo}/pulls/{number}, and each element of
// GET /repos/{owner}/{repo}/commits/{sha}/pulls, which is the same object in its list form (it
// carries merged_at but no merged, so a merge is read from whichever of the two GitHub sent).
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
	// ChangedFiles is how many files the change touches, which a listing of its files that GitHub
	// cut short holds fewer of (FetchPullRequestEnd).
	ChangedFiles int `json:"changed_files"`
	// Locked reports whether GitHub locked the pull request conversation.
	Locked bool `json:"locked"`
	Head   struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
		// Repo is the repository the head branch lives in, which the attribution holds a pull
		// request's head to (headInOwnRepository): a fork's head is another repository, and
		// GitHub sends null for it once a fork is deleted.
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		Repo struct {
			// Archived reports whether GitHub made the base repository read-only.
			Archived bool `json:"archived"`
			// FullName is the pull request's own repository as GitHub names it now, which a
			// rename or a transfer changes. The attribution reads the head against it, not
			// against the name Dispatch stores (headRepositoryOf).
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"base"`
}

// commitPayload is one element of GET /repos/{owner}/{repo}/pulls/{number}/commits, limited to
// the fields FetchPullRequest's first-commit lookup reads.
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

// fetchPullRequestPayload is GET /repos/{owner}/{repo}/pulls/{number} under token, through
// readGitHubPage's bounded retry: a 404 or 410 is ErrPullRequestNotFound — the pull request or
// its repository is gone — and every other failure is githubapp.CheckRepositoryResponse's,
// wrapped naming the pull request, so a 403 the installation is refused is
// githubapp.ErrRepositoryUnreadable, which a caller stamps the row for rather than retrying it
// every pass (RefreshPullRequestHead).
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

// fetchRepositoryParent is the repository GitHub names as owner/repo's parent, the one it was forked
// from (GET /repos/{owner}/{repo}, its `parent`), and "" for a repository that is no fork, read under
// token through readGitHubPage's bounded retry; every failure is
// githubapp.CheckRepositoryResponse's, wrapped naming the repository. A pull request GitHub lists for
// a fork's commit is the parent's only where its repository is this one (parentRepositoryOf).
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

// forkParentOf is fetchRepositoryParent through parents, a memo of the parent of each repository a
// caller reads, keyed by owner/repo lowercased, so one pass reads each fork's parent once.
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

// commitPullPages bounds the pages of one commit's pull requests: a commit is in few pull
// requests, and one GitHub lists in more pages fails its read rather than standing at a part of
// them.
const commitPullPages = 10

// fetchCommitPullPayloads is every pull request GitHub associates with one commit
// (`GET /repos/{owner}/{repo}/commits/{sha}/pulls`), every page GitHub's Link names up to
// commitPullPages, each page through pageRetry's bounded retry under a token of its own and read
// within githubapp.CommitPullRequestsResponseLimit, decoded as the same pullRequestPayload the
// single-pull-request read answers, so both of the head row's GitHub readers build it from one
// type. Dispatch reads this when a result names a commit that is the head of no pull request it has
// an event for, so a pull request opened while Dispatch was not listening is known at once.
//
// A commit the repository does not have answers an empty list, as GitHub's own 422 for it
// does. Every other answer is githubapp.CheckRepositoryResponse's, so a 403 or 404 is
// githubapp.ErrRepositoryUnreadable, which the results read takes as unknown, never as a
// commit it placed elsewhere. A page past the bound is a *githubapp.ResponseTooLargeError and
// answers no pull request, so the results read takes it as a failed read too.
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

// fetchAttributionFacts reads what the issue attribution needs of a pull request already stored
// complete, and nothing else: the pull request (its title, body, head branch and the repository
// that branch lives in, "" where GitHub names none) and then its commits' messages, one page of
// 100 at a time. A complete row already holds every other fact FetchPullRequest reads, its first
// commit's time included, so the backfill makes one call plus one per commits page rather than
// FetchPullRequest's two plus fetchCommitMessages' pages. It answers how many calls it made, a
// failed one included (retries inside readGitHubPage aside), for the backfill's call budget.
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

// commitDate reads one commit's authored time: commit.author.date, or commit.committer.date when
// GitHub reports no author for the commit (an unlinked email still carries a committer date).
// Neither present is a malformed answer.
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
