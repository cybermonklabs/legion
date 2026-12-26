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

const linkedHeadJoin = `join pull_request_heads h on lower(h.repo) = lower(l.repo) and h.number = l.number`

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

var sharedPullRequestHeadRepoQuery = `
	with attributed as (` + headsAttributedWriterRead + `)
	select repo from attributed h
	where (h.head_sha = $2 or exists (
		select from pull_request_former_heads f
		where lower(f.repo) = lower(coalesce(nullif(h.pull_repo, ''), h.repo))
		  and f.number = h.number and f.head_sha = $2
	)) and (h.head_sha = $3 or exists (
		select from pull_request_former_heads f
		where lower(f.repo) = lower(coalesce(nullif(h.pull_repo, ''), h.repo))
		  and f.number = h.number and f.head_sha = $3
	))
	order by repo, number
	limit 1`

// SharedPullRequestHeadRepo reads the repository of a stored open or merged issue pull request
// that has held both commits as heads. An empty repository means no such pull request is stored.
// Attribution and former-head membership use one statement so a concurrent close or reopen
// cannot combine a former lifetime's attribution with the next lifetime's history.
func SharedPullRequestHeadRepo(ctx context.Context, q store.Queryer, issue, from, to string) (string, error) {
	rows, err := queryAttributedHeads(ctx, q, issue, HeadAnswers{}, nil, &[2]string{from, to})
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var repo string
	for rows.Next() {
		if err := rows.Scan(&repo); err != nil {
			return "", err
		}
	}
	return repo, rows.Err()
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
