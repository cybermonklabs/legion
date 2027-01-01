package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadOriginalTaskPull reads an explicitly named pull through the installation for its own repository.
func (a *Attributor) ReadOriginalTaskPull(ctx context.Context, pool *store.Pool, client *githubapp.Client, repository string, number int, now time.Time) (PullRequestHead, error) {
	owner, repo, err := refs.SplitGitHubRepo(repository)
	if err != nil {
		return PullRequestHead{}, err
	}
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return PullRequestHead{}, err
	}
	payload, err := fetchPullRequestPayload(ctx, a.waits, client, token, owner, repo, number)
	if err != nil {
		return PullRequestHead{}, err
	}
	if payload.Number != number || !strings.EqualFold(payload.Base.Repo.FullName, repository) ||
		payload.UpdatedAt == nil || payload.Head.Ref == "" || !commitid.Valid(payload.Head.SHA) ||
		payload.User.Login == "" || payload.Base.Ref == "" || (payload.State != "open" && payload.State != "closed") {
		return PullRequestHead{}, fmt.Errorf("GitHub did not return exact pull request evidence for %s#%d", repository, number)
	}
	headRepo := headRepositoryOf(payload, repository)
	facts := payloadFacts(repository, payload)
	attributed, err := a.attributeHead(ctx, a.waits, slog.Default(), pool, client,
		func(context.Context) (string, error) { return token, nil }, nil,
		headCommitRead{at: payloadCommitHead(payload)}, facts, headRepo, repository, number)
	if err != nil {
		return PullRequestHead{}, err
	}
	head := headRow(repository, "", payload, attributed, &now)
	if attributed.commitReadUnanswered {
		head.CheckedAt = nil
	}
	if attributed.complete {
		facts.CommitMessages, facts.commits = attributed.messages, attributed.commits
		head.attributionCheck = &headAttributionCheck{attributor: a, facts: facts, headRepo: headRepo}
	}
	return head, nil
}

// TaskPullAttributedTo resolves the issue using the named pull's captured inputs and the caller's transaction.
func TaskPullAttributedTo(ctx context.Context, tx pgx.Tx, head PullRequestHead, issue string) (bool, error) {
	check := head.attributionCheck
	if check == nil {
		return false, nil
	}
	attributed, err := check.attributor.headAttribution(ctx, silentLog, tx, check.facts, check.headRepo)
	if err != nil {
		return false, err
	}
	if attributed.commitMessagesCanDecide() && check.facts.CommitMessages == nil && check.facts.commits == nil {
		return false, nil
	}
	return attributed.complete && !attributed.keptForID && attributed.issueKey != nil && *attributed.issueKey == issue, nil
}

// LockTaskPullItemSources takes the locks on the keys and the addresses by which the save of a plan settles storing, the pull
// requests that it stores as GitHub answered, before its first write of one of them. Two pull requests can share a commit, so
// it first ends the holds of their commits, as every write of a head does before these locks. A pull request that it only
// binds leaves a mark, which takes none.
func LockTaskPullItemSources(ctx context.Context, tx pgx.Tx, storing []PullRequestHead) error {
	repos, numbers, sources := make([]string, len(storing)), make([]int, len(storing)), make([]itemSources, len(storing))
	for index, head := range storing {
		repos[index], numbers[index], sources[index] = head.Repo, head.Number, head.itemSources()
	}
	byCommit := slices.SortedFunc(slices.Values(storing), func(a, b PullRequestHead) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Repo), strings.ToLower(b.Repo)), strings.Compare(a.HeadSHA, b.HeadSHA))
	})
	return store.AsOwner(ctx, tx, store.OwnerStoresPullRequestHeads, func(tx pgx.Tx) error {
		for _, head := range byCommit {
			if err := endCommitPullReads(ctx, tx, head.Repo, head.HeadSHA); err != nil {
				return err
			}
		}
		return lockUnfoundItemSources(ctx, tx, repos, numbers, sources...)
	})
}

// RecordObservedTaskPullHead stores provider facts within the plan selection transaction. Where they
// show another pull request than the one that the row credits to an issue, the row loses that issue
// and broker appends the loss, so the transaction holds the owner of the row's issue. The caller
// publishes the returned events after its commit.
func RecordObservedTaskPullHead(ctx context.Context, tx pgx.Tx, broker *events.Broker, head PullRequestHead) ([]model.Event, error) {
	head.IssueKey = nil
	head.AttributionSource = string(sourceNone)
	head.AttributionReason = ""
	head.AttributionComplete = false
	head.CheckedAt = nil
	head.attributionCheck = nil
	var written headWritten
	if err := store.AsOwner(ctx, tx, store.OwnerStoresPullRequestHeads, func(tx pgx.Tx) (err error) {
		written, err = upsertPullRequestHeadInTx(ctx, tx, broker, head)
		return err
	}); err != nil {
		return nil, err
	}
	// The import names this pull request and reads it by its number, so a result's commit read no
	// longer holds back its identity.
	if _, err := tx.Exec(ctx, endCommitReadMark, head.Repo, head.Number); err != nil {
		return nil, fmt.Errorf("end the commit read mark of %s#%d: %w", head.Repo, head.Number, err)
	}
	return written.moved, nil
}

// ReadOpeningGitHubKind distinguishes a GitHub issue from a pull at a native import's repository and number.
func (a *Attributor) ReadOpeningGitHubKind(ctx context.Context, client *githubapp.Client, repository string, number int) (string, error) {
	owner, repo, err := refs.SplitGitHubRepo(repository)
	if err != nil {
		return "", err
	}
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return "", err
	}
	path := fmt.Sprintf("/repos/%s/%s/issues/%d", url.PathEscape(owner), url.PathEscape(repo), number)
	body, status, header, err := readGitHubPage(ctx, a.waits, client, token, path)
	if err != nil {
		return "", err
	}
	if err := githubapp.CheckRepositoryResponse(status, header, body, repository, path); err != nil {
		return "", err
	}
	var issue struct {
		Number        int       `json:"number"`
		RepositoryURL string    `json:"repository_url"`
		PullRequest   *struct{} `json:"pull_request"`
	}
	if err := json.Unmarshal(body, &issue); err != nil {
		return "", err
	}
	repositoryURL, err := url.Parse(issue.RepositoryURL)
	if err != nil || issue.Number != number || !strings.EqualFold(repositoryURL.Path, "/repos/"+repository) {
		return "", fmt.Errorf("GitHub did not return the opening reference %s#%d", repository, number)
	}
	if issue.PullRequest != nil {
		return "pull_request", nil
	}
	return "issue", nil
}

const taskPullAttributionReason = "the selected plan binds this pull request to its original task"

// RecordTaskPullAttribution records the binding's source while the selecting transaction holds the pull and issue locks.
// It preserves the head's checked read and captured read inputs. The caller publishes the returned events after its commit.
func RecordTaskPullAttribution(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo string, number int, issue string, heldOwners ...store.Owner) (appended []model.Event, err error) {
	err = store.AsOwner(ctx, tx, store.OwnerStoresPullRequestHeads, func(tx pgx.Tx) (err error) {
		appended, err = recordTaskPullAttribution(ctx, tx, broker, repo, number, issue, heldOwners...)
		return err
	})
	return appended, err
}

func recordTaskPullAttribution(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo string, number int, issue string, heldOwners ...store.Owner) ([]model.Event, error) {
	left, found, err := headIssueBefore(ctx, tx, repo, number)
	if err != nil {
		return nil, err
	}
	if !found || left != nil && *left != issue {
		return nil, fmt.Errorf("the head of %s#%d cannot be attributed to %s", repo, number, issue)
	}
	head := PullRequestHead{Repo: repo, Number: number, IssueKey: &issue,
		AttributionSource: string(sourceTaskBinding), AttributionReason: taskPullAttributionReason, AttributionComplete: true}
	if err := tx.QueryRow(ctx, `
		update pull_request_heads set issue_key = $3, attribution_source = $4, attribution_complete = true
		where repo = $1 and number = $2 returning url, state`,
		repo, number, issue, head.AttributionSource).Scan(&head.URL, &head.State); err != nil {
		return nil, err
	}
	appended, err := writeHeadAttributionAndLinkRead(ctx, tx, broker, head, left, false, broker != nil && left == nil, heldOwners...)
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, followHeadIssue, repo, number, issue)
	return appended, err
}
