package delivery

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func linkedPullRequestTerms() string {
	return `subjects as (select $1::text as key), ` + refs.IssueRepoTerms + `,
	` + linkedPullsTerm(storedIssueLinkURLs,
		"join issues i on i.key = $1 "+refs.IssueRepoJoin,
		"not "+attributionHeld("link.repo"))
}

func linkedPullsTerm(urls, repoJoin, otherRepo string) string {
	return `linked_pulls as materialized (
		select link.repo as repo, link.number, link.url
		from (` + pullRequestLinksBegin + urls + pullRequestLinksEnd + `) link
		` + repoJoin + `
		where ` + otherRepo + `
	)`
}

const storedIssueLinkURLs = `select url from issue_external_links where issue_key = $1`

const pullRequestLinksQuery = pullRequestLinksBegin + storedIssueLinkURLs + pullRequestLinksEnd

const pullRequestLinksBegin = `
	select parsed.url, lower(parsed.part[1] || '/' || parsed.part[2]) as repo, parsed.part[3]::int as number
	from (
		select l.url, regexp_match(l.url, '` + pullRequestURLPattern + `') as part
		from (`
const pullRequestLinksEnd = `) l
	) parsed
	where parsed.part is not null and parsed.part[2] not in ('.', '..')`

const pullRequestURLPattern = refs.PullRequestURLPattern

// linkedHeadJoin finds a head by its number, which each repository has once, and only then compares the repository: a
// policy keeps lower(repo) out of a request's search.
const linkedHeadJoin = `join lateral (select stored.* from pull_request_heads stored where stored.number = l.number offset 0) h
			on lower(h.repo) = lower(l.repo)`

// LinkedPullRequest is one pull request an issue's external links name in a repository the
// issue does not resolve to (linkedPullRequestTerms).
type LinkedPullRequest struct {
	Repo   string
	Number int
}

var linkedPullRequestsRead = `with recursive ` + linkedPullRequestTerms() + `
	select repo, number from linked_pulls order by url`

// LinkedPullRequests is every pull request the external links of issueKey name in a repository
// the issue does not resolve to, in the order the issue lists its links. The result route reads
// it to say which repositories a result of the issue may name a commit of (api/results_linked.go,
// refuseUnknownCommit), so the route and the results read take one list.
func (a *Attributor) LinkedPullRequests(ctx context.Context, q store.Queryer, issueKey string) ([]LinkedPullRequest, error) {
	rows, err := q.Query(ctx, linkedPullRequestsRead, issueKey)
	if err != nil {
		return nil, fmt.Errorf("read the pull requests %s links: %w", issueKey, err)
	}
	defer rows.Close()
	var linked []LinkedPullRequest
	for rows.Next() {
		var pull LinkedPullRequest
		if err := rows.Scan(&pull.Repo, &pull.Number); err != nil {
			return nil, fmt.Errorf("read the pull requests %s links: %w", issueKey, err)
		}
		linked = append(linked, pull)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the pull requests %s links: %w", issueKey, err)
	}
	return linked, nil
}

// SharedPullRequestHeadRepo reads the repository of a stored open or merged issue pull request
// that has held both commits as heads, the first by repository and number where several have.
// An empty repository means no such pull request is stored.
func (a *Attributor) SharedPullRequestHeadRepo(ctx context.Context, q store.Queryer, issue, from, to string) (string, error) {
	heads, err := a.HeadsAttributedTo(ctx, q, issue, HeadAnswers{}, nil, &SharedCommits{From: from, To: to})
	if err != nil {
		return "", err
	}
	if len(heads) == 0 {
		return "", nil
	}
	return heads[0].Repo, nil
}

// SharedPullRequestItem is SharedPullRequestHeadRepo's pull request where q's viewer may read it,
// chosen in the statement that reads it, with the targets that a copy of it requires. q carries
// the raw viewer; the targets stay required even when no private project exists.
func (a *Attributor) SharedPullRequestItem(ctx context.Context, q store.Queryer, issue, from, to string) (head AttributedHead, targets []string, found bool, err error) {
	heads, err := a.HeadsAttributedTo(ctx, q, issue, HeadAnswers{}, nil, &SharedCommits{From: from, To: to, Targets: &targets})
	if err != nil || len(heads) == 0 {
		return AttributedHead{}, nil, false, err
	}
	return heads[0], targets, true, nil
}

// PullRequestWordsGone reports whether GitHub's last answer was that it does not give the words of pull. Dispatch asks
// again, up to a day later, and a whole read takes the answer back. q reads as the tables' owner.
func PullRequestWordsGone(ctx context.Context, q store.Queryer, pull PullRequestKey) (bool, error) {
	var gone bool
	if err := q.QueryRow(ctx, `select exists (select from pull_request_items
		where repo = $1 and number = $2 and item_claims_gone_since is not null)`, refs.RepoKey(pull.Repo), pull.Number).Scan(&gone); err != nil {
		return false, fmt.Errorf("read whether GitHub gives the words of %s#%d: %w", pull.Repo, pull.Number, err)
	}
	return gone, nil
}

func headAttributedQuery() string {
	return `with recursive ` + linkedPullRequestTerms() + `
	select exists (
		select 1 from pull_request_heads
		where issue_key = $1 and head_sha = $2 and state in ('open', 'merged')
	) or exists (
		select 1 from linked_pulls l
		` + linkedHeadJoin + `
		where h.head_sha = $2 and h.state in ('open', 'merged')
	)`
}

// HeadAttributedTo reports whether sha is the head of an open or merged pull request that is
// issueKey's: attributed to it, or linked from it in a repository it does not resolve to
// (linkedPullRequestTerms). It is the test a `before_merge` result's commit passes to stand at
// one of the heads its check is compared with. A closed-unmerged pull request's head proves
// nothing. A pull request attributed to another issue never answers for this one; the results
// read asks this about the check's own issue, so a child's pull request never answers for a
// check above it (api/results_comparison.go's comparisonReader).
func (a *Attributor) HeadAttributedTo(ctx context.Context, pool *store.Pool, issueKey, sha string) (bool, error) {
	var found bool
	if err := pool.QueryRow(ctx, a.headQuery, issueKey, sha).Scan(&found); err != nil {
		return false, fmt.Errorf("read the pull request heads of %s at %s: %w", issueKey, sha, err)
	}
	return found, nil
}

var mergeInQuery = `
	select ` + mergedColumns + ` from (
		select distinct h.repo, h.number, h.base_ref, h.head_sha, h.merge_commit_sha,
			h.merged_at, h.attribution_rule
		from linked_pulls l
		` + linkedHeadJoin + `
		where lower(l.repo) = lower($2) and h.state = 'merged'
	) merged
	order by ` + NewestMergeFirst
